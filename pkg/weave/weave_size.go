package weave

import (
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

const defaultLinesPerPoint = 50

type weaveSizeReport struct {
	Schema    string `json:"schema"`
	Verdict   string `json:"verdict"`
	Points    int    `json:"points"`
	Budget    int    `json:"budget"`
	Net       int    `json:"net_production_lines"`
	Dimension string `json:"dimension,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func productionFile(file string) bool {
	file = strings.ToLower(file)
	for _, part := range strings.Split(path.Dir(file), "/") {
		switch part {
		case "test", "tests", "testdata", "docs", "doc":
			return false
		}
	}
	name := path.Base(file)
	switch path.Ext(name) {
	case ".md", ".mdx", ".rst", ".adoc":
		return false
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	return stem != "readme" && !strings.HasSuffix(stem, "_test") && !strings.HasPrefix(stem, "test_") && !strings.HasSuffix(stem, ".test") && !strings.HasSuffix(stem, ".spec")
}

// Compare require paths, not added diff lines: a version bump or regrouping
// a require block does not introduce a dependency.
func reviewModules(dir, rev, file string) ([]string, error) {
	raw, err := exec.Command(gitBin(), "-C", dir, "show", rev+":"+file).Output()
	if err != nil {
		// A new or deleted go.mod has no requirements on the missing side.
		if out, e := exec.Command(gitBin(), "-C", dir, "ls-tree", rev, "--", ":(literal)"+file).Output(); e == nil && len(out) == 0 {
			return nil, nil
		}
		return nil, err
	}
	m, err := modfile.ParseLax(file, raw, nil)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, r := range m.Require {
		paths = append(paths, r.Mod.Path)
	}
	return paths, nil
}

// allow lists module paths a reviewer accepted. The item's own text is never
// read for this: a report from outside could name a module.
func reviewSize(dir, base string, it *weaveItem, perPoint int, reason string, allow []string) (weaveSizeReport, error) {
	r := weaveSizeReport{Schema: "bashy-size-v1", Points: it.Points, Budget: it.Points * perPoint, Verdict: "just enough"}
	if it.Points <= 0 {
		r.Verdict = "not gated: no points"
		return r, nil
	}
	raw, err := exec.Command(gitBin(), "-C", dir, "diff", "--no-renames", "--numstat", "-z", base+"..HEAD").Output()
	if err != nil {
		return r, err
	}
	for _, row := range strings.Split(string(raw), "\x00") {
		fields := strings.SplitN(row, "\t", 3)
		if len(fields) != 3 {
			continue
		}
		file := fields[2]
		if productionFile(file) {
			add, _ := strconv.Atoi(fields[0])
			del, _ := strconv.Atoi(fields[1])
			r.Net += add - del
		}
		if path.Base(file) != "go.mod" {
			continue
		}
		before, err := reviewModules(dir, base, file)
		if err != nil {
			return r, err
		}
		after, err := reviewModules(dir, "HEAD", file)
		if err != nil {
			return r, err
		}
		for _, dep := range after {
			if !slices.Contains(before, dep) && !slices.Contains(allow, dep) {
				r.Dimension = "new dependency " + dep
				break
			}
		}
	}
	switch {
	case r.Dimension != "":
	case r.Net > 400:
		r.Dimension = "over 400 net production lines"
	case r.Net > 3*r.Budget:
		r.Dimension = "over 3x the points budget"
	case 2*r.Net > 3*r.Budget:
		r.Verdict = "a bit much"
		r.Reason = strings.TrimSpace(reason)
		if r.Reason == "" || strings.ContainsAny(r.Reason, "\r\n") {
			r.Reason = ""
			r.Dimension = "one-line explanation required"
		}
		return r, nil
	default:
		return r, nil
	}
	r.Verdict = "spree"
	return r, nil
}

func (r weaveSizeReport) note(id int64) string {
	summary := fmt.Sprintf("%s (%d net production lines, budget %d)", r.Verdict, r.Net, r.Budget)
	if dep, ok := strings.CutPrefix(r.Dimension, "new dependency "); ok {
		return fmt.Sprintf("%s: %s; remove it, or a reviewer who accepts it reruns bashy weave review %d --allow-dep %s", summary, r.Dimension, id, dep)
	}
	if r.Verdict == "spree" {
		return summary + ": " + r.Dimension + "; redo smaller or split the extra with bashy todo add --no-sprint TITLE"
	}
	if r.Dimension != "" {
		return fmt.Sprintf("%s: %s; run bashy weave review %d --reason TEXT", summary, r.Dimension, id)
	}
	if r.Reason != "" {
		return summary + ": " + r.Reason
	}
	return summary
}
