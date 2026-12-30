package git

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// The size guard of a confined read. A read that a gateway lowered runs for
// somebody who is not at the machine, in a child that must stay small: file
// content is weighed before it is loaded, by the size its object header or
// its directory entry states. Nothing here acts on an unconfined call.

// confinedReadLimit is the file content, in bytes, that one confined answer
// loads: a single file above it is named in one line instead of shown, and
// the files of one comparison share it.
const confinedReadLimit = 8 << 20

// confinedLineLimit is the same bound counted in lines, both sides of every
// compared file together; short lines make a small file an expensive diff.
const confinedLineLimit = 50000

func confinedRead() bool { return os.Getenv(gitConfinedEnv) != "" }

func tooLargeLine(name string, size int64) string {
	return fmt.Sprintf("%s: too large to show from away (%d MB)\n", name, (size+(1<<20)-1)>>20)
}

// withheldBlobs maps the stand-in blob of a work tree file that was not read
// to the file's size. A stand-in's id comes from its own marker text, so the
// entry can mean nothing else.
var withheldBlobs sync.Map

// withholdBlob stores a stand-in for a work tree file of the given size.
func withholdBlob(s storer.EncodedObjectStorer, name string, size int64) (plumbing.Hash, error) {
	blob := &plumbing.MemoryObject{}
	blob.SetType(plumbing.BlobObject)
	fmt.Fprintf(blob, "not read: %d bytes in %s\n", size, name)
	hash, err := s.SetEncodedObject(blob)
	if err == nil {
		withheldBlobs.Store(hash, size)
	}
	return hash, err
}

// changeSideSize is the content size of one side of a change, read from the
// object header. withheld marks a stand-in, whose content was never read.
func changeSideSize(e object.ChangeEntry) (size int64, withheld bool, err error) {
	if e.Name == "" || e.TreeEntry.Mode == filemode.Submodule {
		return 0, false, nil
	}
	if v, ok := withheldBlobs.Load(e.TreeEntry.Hash); ok {
		return v.(int64), true, nil
	}
	size, err = e.Tree.EntrySize(&e.TreeEntry)
	return size, false, err
}

// confinedWithheld reports a change whose content a confined read does not
// load, with the sizes of its two sides.
func confinedWithheld(c *object.Change) (from, to int64, withheld bool, err error) {
	if !confinedRead() {
		return 0, 0, false, nil
	}
	from, fromHeld, err := changeSideSize(c.From)
	if err != nil {
		return 0, 0, false, err
	}
	to, toHeld, err := changeSideSize(c.To)
	if err != nil {
		return 0, 0, false, err
	}
	return from, to, fromHeld || toHeld || from > confinedReadLimit || to > confinedReadLimit, nil
}

// confinedGuard shares the limits among the files of one confined patch and
// keeps the lines that stand for what was not shown. A nil guard, as every
// unconfined call has, admits everything and adds nothing.
type confinedGuard struct {
	bytes   int64
	lines   int
	notices strings.Builder
	more    int
}

// confinedAdmit keeps the changes a confined patch may load.
func confinedAdmit(changes object.Changes) (*confinedGuard, object.Changes, error) {
	if !confinedRead() {
		return nil, changes, nil
	}
	g := &confinedGuard{}
	kept := make(object.Changes, 0, len(changes))
	for _, c := range changes {
		ok, err := g.admit(c)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			kept = append(kept, c)
		}
	}
	return g, kept, nil
}

func (g *confinedGuard) admit(c *object.Change) (bool, error) {
	name := c.To.Name
	if name == "" {
		name = c.From.Name
	}
	from, to, withheld, err := confinedWithheld(c)
	if err != nil {
		return false, err
	}
	switch {
	case from > confinedReadLimit || to > confinedReadLimit:
		g.notices.WriteString(tooLargeLine(name, max(from, to)))
		return false, nil
	case withheld || g.bytes+from+to > confinedReadLimit:
		g.more++
		return false, nil
	}
	lines := 0
	for _, side := range []object.ChangeEntry{c.From, c.To} {
		text, err := changeSideContent(side)
		if err != nil {
			return false, err
		}
		lines += strings.Count(text, "\n")
	}
	switch {
	case lines > confinedLineLimit:
		g.note(name, fmt.Sprintf("too many lines to show from away (%d lines)", lines))
		return false, nil
	case g.lines+lines > confinedLineLimit:
		g.more++
		return false, nil
	}
	g.bytes += from + to
	g.lines += lines
	return true, nil
}

func (g *confinedGuard) note(name, what string) {
	fmt.Fprintf(&g.notices, "%s: %s\n", name, what)
}

// wrap puts the one-line notices before the patch, where a later cut of the
// answer cannot lose them, and ends a patch that left files out by saying so.
func (g *confinedGuard) wrap(patch string) string {
	if g == nil {
		return patch
	}
	out := g.notices.String() + patch
	switch {
	case g.more == 1:
		out += "1 more changed file is left out: the answer would be too long from away. Find it with --name-only, then ask for it alone after --.\n"
	case g.more > 1:
		out += fmt.Sprintf("%d more changed files are left out: the answer would be too long from away. List them with --name-only, then ask for one after --.\n", g.more)
	}
	return out
}

// confinedBlobNotice is the line that stands for a blob too large to print,
// "" when it may be printed. Only the object header is read.
func confinedBlobNotice(s storer.EncodedObjectStorer, hash plumbing.Hash, name string) (string, error) {
	if !confinedRead() {
		return "", nil
	}
	size, err := s.EncodedObjectSize(hash)
	if err != nil || size <= confinedReadLimit {
		return "", err
	}
	return tooLargeLine(name, size), nil
}
