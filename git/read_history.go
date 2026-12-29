package git

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func historySummary(repo *gogit.Repository, base, target *object.Tree, paths []string, mode string, nul ...bool) (string, error) {
	if mode == "--stat" {
		return diffStatTrees(repo, base, target, paths, false, "")
	}
	if mode == "--shortstat" || mode == "--numstat" {
		entries, err := treeStatEntries(repo, base, target, paths, false, "")
		if err != nil || len(entries) == 0 {
			return "", err
		}
		var out strings.Builder
		ins, del := 0, 0
		for _, e := range entries {
			ins += e.ins
			del += e.del
			if e.isBinary {
				fmt.Fprintf(&out, "-\t-\t%s", diffNameLine(e.path, false))
			} else {
				fmt.Fprintf(&out, "%d\t%d\t%s", e.ins, e.del, diffNameLine(e.path, false))
			}
		}
		if mode == "--shortstat" {
			return renderShortStat(len(entries), ins, del), nil
		}
		return out.String(), nil
	}
	if renamed, err := treeRenames(base, target); err != nil || renamed {
		return "", ErrUnsupported
	}
	rows, err := readTreeChanges(base, target, true, paths)
	if err != nil {
		return "", ErrUnsupported
	}
	return (readDiffOptions{nameOnly: mode == "--name-only", nameStatus: mode == "--name-status", nul: len(nul) > 0 && nul[0]}).render(rows), nil
}

func appendHistoryDiff(b *strings.Builder, summary string, oneline, custom bool, format string) {
	if summary == "" {
		return
	}
	if !oneline && (!custom || format != "") {
		b.WriteByte('\n')
	}
	b.WriteString(summary)
}

func parseReadPretty(value string) (format string, custom, oneline, terminator bool, err error) {
	switch {
	case value == "medium":
		return "", false, false, true, nil
	case value == "oneline":
		return "", false, true, true, nil
	case strings.HasPrefix(value, "format:"):
		return strings.TrimPrefix(value, "format:"), true, false, false, nil
	case strings.HasPrefix(value, "tformat:"):
		return strings.TrimPrefix(value, "tformat:"), true, false, true, nil
	case value == "" || strings.Contains(value, "%"):
		return value, true, false, true, nil
	default:
		return "", false, false, false, ErrUnsupported
	}
}

func needsFormatAbbrev(format string) bool {
	return strings.Contains(format, "%h") || strings.Contains(format, "%t") || strings.Contains(format, "%p")
}

func branchFormat(repo *gogit.Repository, ref *plumbing.Reference, current bool, format string) (string, error) {
	var out strings.Builder
	for {
		text, rest, found := strings.Cut(format, "%")
		out.WriteString(text)
		if !found {
			return out.String(), nil
		}
		if len(rest) >= 2 {
			if b, err := strconv.ParseUint(rest[:2], 16, 8); err == nil && isLowerHex(strings.ToLower(rest[:2])) {
				out.WriteByte(byte(b))
				format = rest[2:]
				continue
			}
		}
		if strings.HasPrefix(rest, "%") {
			out.WriteByte('%')
			format = rest[1:]
			continue
		}
		atom, next, ok := strings.Cut(rest, ")")
		if !ok || !strings.HasPrefix(atom, "(") {
			return "", ErrUnsupported
		}
		format = next
		atom = atom[1:]
		if ref == nil {
			if !slices.Contains([]string{"refname", "refname:short", "objecttype", "objectname", "objectname:short", "subject", "creatordate:short", "HEAD"}, atom) {
				return "", ErrUnsupported
			}
			continue
		}
		switch atom {
		case "refname":
			out.WriteString(ref.Name().String())
		case "refname:short":
			short := ref.Name().Short()
			for _, rule := range plumbing.RefRevParseRules {
				other := plumbing.ReferenceName(fmt.Sprintf(rule, short))
				if other != ref.Name() {
					if _, err := repo.Reference(other, false); err == nil {
						short = strings.TrimPrefix(ref.Name().String(), "refs/")
						break
					}
				}
			}
			out.WriteString(short)
		case "objecttype":
			obj, err := repo.Object(plumbing.AnyObject, ref.Hash())
			if err != nil {
				return "", err
			}
			out.WriteString(obj.Type().String())
		case "objectname":
			out.WriteString(ref.Hash().String())
		case "objectname:short":
			abbr, err := newAbbreviator(repo)
			if err != nil {
				return "", err
			}
			out.WriteString(abbr.abbrev(ref.Hash(), 0))
		case "subject":
			obj, err := repo.Object(plumbing.AnyObject, ref.Hash())
			if err != nil {
				return "", err
			}
			var message string
			switch obj := obj.(type) {
			case *object.Commit:
				message = obj.Message
			case *object.Tag:
				message = obj.Message
			}
			subject, _ := commitSubjectBody(message)
			out.WriteString(subject)
		case "creatordate:short":
			obj, err := repo.Object(plumbing.AnyObject, ref.Hash())
			if err != nil {
				return "", err
			}
			// The tagger's date of an annotated tag, else the committer's; empty
			// for a tag of a tree or blob, as git prints it.
			switch obj := obj.(type) {
			case *object.Commit:
				out.WriteString(obj.Committer.When.Format(time.DateOnly))
			case *object.Tag:
				if !obj.Tagger.When.IsZero() {
					out.WriteString(obj.Tagger.When.Format(time.DateOnly))
				}
			}
		case "HEAD":
			if current {
				out.WriteByte('*')
			} else {
				out.WriteByte(' ')
			}
		default:
			return "", ErrUnsupported
		}
	}
}

// walkAllLog seeds the date-ordered walk with HEAD, then refs in name order.
// Insert parents behind entries with the same date, as Git's revision walk does.
func walkAllLog(repo *gogit.Repository, emit func(*object.Commit) error) error {
	iter, err := repo.References()
	if err != nil {
		return err
	}
	var refs []plumbing.ReferenceName
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		if strings.HasPrefix(ref.Name().String(), "refs/") {
			refs = append(refs, ref.Name())
		}
		return nil
	}); err != nil {
		return err
	}
	slices.Sort(refs)
	var tips []*object.Commit
	for _, name := range append([]plumbing.ReferenceName{plumbing.HEAD}, refs...) {
		ref, err := repo.Reference(name, true)
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		o, err := readPeeledObject(repo, ref.Hash(), true)
		if err != nil {
			return err
		}
		if c, ok := o.(*object.Commit); ok {
			tips = append(tips, c)
		}
	}
	return walkLogTips(repo, tips, emit)
}

func walkLogTips(repo *gogit.Repository, tips []*object.Commit, emit func(*object.Commit) error) error {
	var queue []*object.Commit
	seen := map[plumbing.Hash]bool{}
	add := func(c *object.Commit) {
		if seen[c.Hash] {
			return
		}
		seen[c.Hash] = true
		i := sort.Search(len(queue), func(i int) bool { return queue[i].Committer.When.Before(c.Committer.When) })
		queue = slices.Insert(queue, i, c)
	}
	for _, tip := range tips {
		add(tip)
	}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if err := emit(c); err != nil {
			return err
		}
		for _, h := range c.ParentHashes {
			if seen[h] {
				continue
			}
			parent, err := repo.CommitObject(h)
			if err != nil {
				return err
			}
			add(parent)
		}
	}
	return nil
}
