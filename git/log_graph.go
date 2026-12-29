package git

import (
	"slices"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

type logEntry struct {
	commit  *object.Commit
	summary string
}

func logDecorations(repo *gogit.Repository, full bool) (map[plumbing.Hash]string, error) {
	labels := map[plumbing.Hash]string{}
	iter, err := repo.References()
	if err != nil {
		return nil, err
	}
	var names []plumbing.ReferenceName
	err = iter.ForEach(func(r *plumbing.Reference) error {
		n := r.Name()
		if n.IsTag() || n.IsBranch() || n.IsRemote() || n == "refs/stash" {
			names = append(names, n)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	display := func(n plumbing.ReferenceName) string {
		if full {
			return n.String()
		}
		return n.Short()
	}
	head, _ := repo.Reference(plumbing.HEAD, false)
	if head != nil {
		if ref, e := repo.Head(); e == nil {
			label := "HEAD"
			if head.Type() == plumbing.SymbolicReference {
				label += " -> " + display(head.Target())
			}
			labels[ref.Hash()] = label
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	for _, n := range names {
		if head != nil && head.Target() == n {
			continue
		}
		ref, e := repo.Reference(n, true)
		if e != nil {
			continue
		}
		h := ref.Hash()
		label := display(n)
		if n.IsTag() {
			obj, e := readPeeledObject(repo, h, true)
			if e != nil {
				return nil, e
			}
			h = obj.ID()
			label = "tag: " + label
		}
		if labels[h] != "" {
			labels[h] += ", "
		}
		labels[h] += label
	}
	return labels, nil
}

func decoration(label string) string {
	if label == "" {
		return ""
	}
	return " (" + label + ")"
}

// Delay a parent until all of its children have been printed. Prefer the
// most recently opened branch, so a merged topic stays together.
func graphOrder(entries []logEntry, firstParent bool) []logEntry {
	if firstParent {
		return entries
	}
	byID := make(map[plumbing.Hash]logEntry, len(entries))
	children := map[plumbing.Hash]int{}
	for _, e := range entries {
		byID[e.commit.Hash] = e
		for _, p := range e.commit.ParentHashes {
			children[p]++
		}
	}
	var ready []logEntry
	for _, e := range entries {
		if children[e.commit.Hash] == 0 {
			ready = append(ready, e)
		}
	}
	slices.SortStableFunc(ready, func(a, b logEntry) int { return b.commit.Committer.When.Compare(a.commit.Committer.When) })
	slices.Reverse(ready)
	out := entries[:0]
	for len(ready) > 0 {
		i := len(ready) - 1
		e := ready[i]
		ready = ready[:i]
		out = append(out, e)
		for _, p := range e.commit.ParentHashes {
			children[p]--
			if parent, ok := byID[p]; ok && children[p] == 0 {
				ready = append(ready, parent)
			}
		}
	}
	return out
}

// Each column names the next commit expected on that line of ancestry.
type logGraph struct{ lanes []plumbing.Hash }

func (g *logGraph) draw(c *object.Commit, firstParent bool, text string, blank bool) (string, error) {
	before := len(g.lanes)
	col := slices.Index(g.lanes, c.Hash)
	if col < 0 {
		col = len(g.lanes)
		g.lanes = append(g.lanes, c.Hash)
	}
	n := len(g.lanes)
	parents := c.ParentHashes
	if firstParent && len(parents) > 1 {
		parents = parents[:1]
	}
	width := n
	left, right := strings.Repeat("| ", col), strings.Repeat("| ", n-col-1)
	mark := left + "* " + right
	transition := ""
	switch len(parents) {
	case 0:
		g.lanes = slices.Delete(g.lanes, col, col+1)
		if right != "" {
			transition = left + " " + strings.Repeat("/ ", n-col-1) + " "
		}
	case 1:
		target := slices.Index(g.lanes, parents[0])
		if target < 0 {
			g.lanes[col] = parents[0]
			break
		}
		if target != col-1 && target != col+1 {
			return "", ErrUnsupported
		}
		join := min(target, col)
		transition = strings.Repeat("| ", join) + "|/" + strings.Repeat(" /", n-join-2) + "  "
		g.lanes = slices.Delete(g.lanes, col, col+1)
	case 2:
		if slices.Contains(g.lanes, parents[0]) || slices.Contains(g.lanes, parents[1]) {
			return "", ErrUnsupported
		}
		width++
		mark = left + "*   " + strings.Repeat("\\ ", n-col-1)
		transition = left + "|\\" + strings.Repeat(" \\", n-col-1) + "  "
		g.lanes[col] = parents[0]
		g.lanes = slices.Insert(g.lanes, col+1, parents[1])
	default:
		return "", ErrUnsupported
	}
	pad := strings.Repeat("| ", len(g.lanes)) + strings.Repeat("  ", width-len(g.lanes))
	var out strings.Builder
	if blank {
		out.WriteString(strings.Repeat("| ", before) + strings.Repeat("  ", width-before) + "\n")
	}
	for i, line := range strings.Split(text, "\n") {
		if i == 0 {
			out.WriteString(mark)
		} else {
			out.WriteByte('\n')
			if transition != "" {
				out.WriteString(transition)
				transition = ""
			} else {
				out.WriteString(pad)
			}
		}
		out.WriteString(line)
	}
	if transition != "" {
		out.WriteString("\n" + transition)
	}
	return out.String(), nil
}
