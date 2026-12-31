//go:build unix

package git

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// A pack is hostile data too. This one is about 1 MB and holds three files
// that cost 400 MB to produce:
//
//	x.txt  states 5 bytes, as a delta on a base of 400 MB
//	y.txt  states 10 bytes and unpacks to 400 MB
//	z.txt  is a delta whose own text states 20 bytes and unpacks to 400 MB
//
// A confined read weighs x.txt by its base and says the line for a large
// file; the two that unpack to more than they state are stopped at the
// stated length. No form may take the child out of its limits.
func TestConfinedHostilePackChild(t *testing.T) {
	const huge = 400 << 20
	ws := t.TempDir()
	repo := filepath.Join(ws, "repo")
	seedRepo(t, repo)

	deflate := func(data []byte) []byte {
		var b bytes.Buffer
		w, _ := zlib.NewWriterLevel(&b, zlib.BestSpeed)
		w.Write(data)
		w.Close()
		return b.Bytes()
	}
	zeros := deflate(make([]byte, huge))
	entry := func(kind byte, size int64) []byte {
		b := kind<<4 | byte(size&0x0f)
		var out []byte
		for size >>= 4; size > 0; size >>= 7 {
			out = append(out, b|0x80)
			b = byte(size & 0x7f)
		}
		return append(out, b)
	}
	back := func(n int64) []byte { // the distance to a base
		out := []byte{byte(n & 0x7f)}
		for n >>= 7; n > 0; n >>= 7 {
			n--
			out = append([]byte{0x80 | byte(n&0x7f)}, out...)
		}
		return out
	}
	const blob, delta = 3, 6
	ids := map[string]plumbing.Hash{}
	offsets := map[string]int64{}
	pack := []byte("PACK\x00\x00\x00\x02\x00\x00\x00\x05")
	add := func(name string, parts ...[]byte) {
		ids[name] = plumbing.ComputeHash(plumbing.BlobObject, []byte("hostile "+name))
		offsets[name] = int64(len(pack))
		for _, part := range parts {
			pack = append(pack, part...)
		}
	}
	add("base", entry(blob, huge), zeros)
	copyFive := append(binary.AppendUvarint(binary.AppendUvarint(nil, huge), 5), 0x90, 0x05)
	add("x", entry(delta, int64(len(copyFive))), back(int64(len(pack))-offsets["base"]), deflate(copyFive))
	add("y", entry(blob, 10), zeros)
	add("small", entry(blob, 6), deflate([]byte("small\n")))
	add("z", entry(delta, 20), back(int64(len(pack))-offsets["small"]), zeros)
	sum := sha1.Sum(pack)
	pack = append(pack, sum[:]...)

	names := []string{"base", "x", "y", "small", "z"}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(ids[a].String(), ids[b].String()) })
	idx := []byte("\xfftOc\x00\x00\x00\x02")
	var fan [256]uint32
	for _, name := range names {
		for i := int(ids[name][0]); i < 256; i++ {
			fan[i]++
		}
	}
	for _, n := range fan {
		idx = binary.BigEndian.AppendUint32(idx, n)
	}
	for _, name := range names {
		id := ids[name]
		idx = append(idx, id[:]...)
	}
	idx = append(idx, make([]byte, 4*len(names))...) // checksums of the entries: not read
	for _, name := range names {
		idx = binary.BigEndian.AppendUint32(idx, uint32(offsets[name]))
	}
	idx = append(idx, sum[:]...)
	idxSum := sha1.Sum(idx)
	idx = append(idx, idxSum[:]...)
	dir := filepath.Join(repo, ".git", "objects", "pack")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "pack-"+plumbing.Hash(sum).String()+".pack", pack)
	writeTestFile(t, dir, "pack-"+plumbing.Hash(sum).String()+".idx", idx)
	t.Logf("pack of %d bytes", len(pack))

	// Three commits, each adding one of the files next to an ordinary one.
	r, err := gogit.PlainOpen(repo)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.Head()
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := first.Tree()
	if err != nil {
		t.Fatal(err)
	}
	store := func(o interface {
		Encode(plumbing.EncodedObject) error
	}) plumbing.Hash {
		obj := r.Storer.NewEncodedObject()
		if err := o.Encode(obj); err != nil {
			t.Fatal(err)
		}
		hash, err := r.Storer.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	note := r.Storer.NewEncodedObject()
	note.SetType(plumbing.BlobObject)
	w, _ := note.Writer()
	w.Write([]byte("an ordinary note\n"))
	w.Close()
	noteHash, err := r.Storer.SetEncodedObject(note)
	if err != nil {
		t.Fatal(err)
	}
	entries := append(slices.Clone(tree.Entries), object.TreeEntry{Name: "note.txt", Mode: filemode.Regular, Hash: noteHash})
	parent := first.Hash
	who := object.Signature{Name: "Test", Email: "test@example.invalid", When: time.Unix(1800000000, 0)}
	for _, name := range []string{"x", "y", "z"} {
		entries = append(entries, object.TreeEntry{Name: name + ".txt", Mode: filemode.Regular, Hash: ids[name]})
		parent = store(&object.Commit{Author: who, Committer: who, Message: "add " + name + "\n", TreeHash: store(&object.Tree{Entries: entries}), ParentHashes: []plumbing.Hash{parent}})
		if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName("refs/tags/"+name), parent)); err != nil {
			t.Fatal(err)
		}
	}

	const line = "x.txt: too large to show from away (400 MB)"
	for _, c := range []struct {
		args string
		want []string // nil: only the limits are asked
	}{
		{"show x:x.txt", []string{line}},
		{"show x", []string{line, "+an ordinary note"}},
		{"diff x~1 x", []string{line, "+an ordinary note"}},
		{"log -p -1 x", []string{line, "+an ordinary note"}},
		{"diff x~1 x --stat", []string{"note.txt", "x.txt", "Bin"}},
		{"diff x~1 x --numstat", []string{"-\t-\tx.txt", "1\t0\tnote.txt"}},
		{"show --stat x", []string{"note.txt", "x.txt"}},
		{"diff x~1 x --name-status", []string{"A\tx.txt"}},
		{"diff x", []string{line}},
		{"diff x --stat", []string{"x.txt"}},
		{"show y:y.txt", nil}, {"show y", nil}, {"diff x y", nil}, {"diff x y --stat", nil}, {"log -p -1 y", nil},
		{"show z:z.txt", nil}, {"show z", nil}, {"diff y z", nil}, {"diff y z --numstat", nil}, {"diff z", nil},
		{"log --oneline z", []string{"add x", "add y", "add z"}},
	} {
		run := confinedChildAt(t, repo, ws, strings.Fields(c.args)...)
		run.bounded(t, c.args)
		if c.want != nil && run.exit != 0 {
			t.Errorf("%s: exit %d: %s", c.args, run.exit, run.stderr)
		}
		for _, want := range c.want {
			if !strings.Contains(run.stdout, want) {
				t.Errorf("%s: want %q in\n%.600s%s", c.args, want, run.stdout, run.stderr)
			}
		}
		if strings.Contains(run.stdout, "\x00\x00\x00\x00") {
			t.Errorf("%s: shows what was unpacked", c.args)
		}
		t.Logf("%-26s exit %d, %3d MB, %v  %.90q", c.args, run.exit, run.peak>>20, run.took.Round(time.Millisecond), run.stderr)
	}
}
