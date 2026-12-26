// Package treecmd implements a pure-Go tree(1): a recursive, indented listing of
// a directory using box-drawing connectors, ending with a directory/file count.
//
// Defaults match the classic tool: hidden entries (dot-files) are omitted unless
// -a is given. -L limits depth, -d lists directories only. The opt-in --agentic
// flag additionally skips .gitignore'd and noise paths (node_modules/.git/
// vendor/…) via coreutils/pkg/ignore — useful for orienting in a codebase
// without drowning in dependency trees — and reports how many paths it hid.
package treecmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/qiangli/coreutils/pkg/ignore"
	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/flagwish"
	"github.com/qiangli/yoke/pkg/lens/provider/core"
	"github.com/qiangli/yoke/pkg/lens/stream"
	"github.com/qiangli/yoke/pkg/lens/view"
	"github.com/qiangli/yoke/pkg/ref"
)

var cmd = &tool.Tool{
	Name:     "tree",
	Synopsis: "List the contents of directories in a tree-like format.",
	Usage:    "tree [-ad] [-L level] [--depth=N] [--json] [--agentic] [LOCATOR...]",
}

func init() { cmd.Run = run; tool.Register(cmd) }

type walkOpts struct {
	all      bool
	dirsOnly bool
	level    int // max depth; <=0 = unlimited
	matcher  *ignore.Matcher
}

type counter struct{ dirs, files int }

func run(rc *tool.RunContext, args []string) int {
	fs := tool.NewFlags(cmd.Name)
	all := fs.BoolP("all", "a", false, "list hidden (dot) files too")
	dirsOnly := fs.BoolP("dirs-only", "d", false, "list directories only")
	level := fs.IntP("level", "L", -1, "descend only LEVEL directories deep")
	depth := fs.Int("depth", -1, "maximum descent depth")
	jsonView := fs.Bool("json", false, "emit the bashy-graph-v1 stream (one LOCATOR)")
	agentic := fs.Bool("agentic", false, "opt-in: also skip .gitignore'd and noise paths (node_modules, .git, …)")

	operands, code := flagwish.ParseUpstream(rc, cmd, fs, args)
	if code >= 0 {
		return code
	}
	roots := operands
	if len(roots) == 0 {
		roots = []string{"."}
	}
	// A stream is one snapshot of one source: two concatenated frames are not
	// a stream any consumer reads.
	if *jsonView && len(roots) > 1 {
		return tool.UsageError(rc, cmd, "--json frames one locator per stream (got %d)", len(roots))
	}

	status := 0
	var total counter
	classic := false
	for _, root := range roots {
		if *jsonView || *depth >= 0 || looksLikeLocator(root) {
			loc, err := ref.ParseLocator(root)
			if err != nil {
				fmt.Fprintf(rc.Err, "tree: %s: %v\n", root, err)
				status = 1
				continue
			}
			if loc.Scheme != "dir" {
				fmt.Fprintf(rc.Err, "tree: %s: provider %q is not registered\n", root, loc.Scheme)
				status = 1
				continue
			}
			base := rc.Path(".")
			if filepath.IsAbs(loc.Target) {
				base = string(filepath.Separator)
			}
			p := core.NewDir(base, *agentic)
			limit := *depth
			if limit < 0 {
				limit = *level
			}
			if *jsonView {
				if err := writeStream(rc, p, loc, limit, *agentic); err != nil {
					fmt.Fprintf(rc.Err, "tree: %s: %v\n", root, err)
					status = 1
				}
				continue
			}
			if err := view.Render(rc.Ctx, rc.Out, p, loc, "tree", limit, false); err != nil {
				fmt.Fprintf(rc.Err, "tree: %s: %v\n", root, err)
				status = 1
			}
			continue
		}
		classic = true
		o := walkOpts{all: *all, dirsOnly: *dirsOnly, level: *level}
		if *agentic {
			o.matcher = ignore.New(rc.Path(root))
		}
		fmt.Fprintln(rc.Out, root)
		if err := walk(rc, rc.Path(root), "", 1, o, &total); err != nil {
			fmt.Fprintf(rc.Err, "tree: %s: %v\n", root, err)
			status = 1
		}
		if n := o.matcher.Hidden(); n > 0 {
			fmt.Fprintf(rc.Err, "tree: --agentic skipped %d ignored path(s)\n", n)
		}
	}

	if !classic {
		return status
	}
	dirWord, fileWord := "directories", "files"
	if total.dirs == 1 {
		dirWord = "directory"
	}
	if total.files == 1 {
		fileWord = "file"
	}
	fmt.Fprintf(rc.Out, "\n%d %s, %d %s\n", total.dirs, dirWord, total.files, fileWord)
	return status
}

// writeStream emits the bashy-graph-v1 stream of loc. It is the same library
// call `lens -t graph dir:LOC` pulls through (Sprint 446 S19: pull and push
// are the same bytes); --agentic filters the walk, so it is part of the
// query the cursor is bound to.
func writeStream(rc *tool.RunContext, p core.Provider, loc ref.Locator, limit int, agentic bool) error {
	g, err := view.PullGraph(rc.Ctx, p, loc, limit)
	if err != nil {
		return err
	}
	query := view.PullQuery(limit)
	if agentic {
		query += "&agentic=true"
	}
	return stream.Encode(rc.Out, g, loc.Scheme, query)
}

func looksLikeLocator(s string) bool {
	if len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return false
	}
	return s != "" && (s[0] != '/' && len(s) > 1 && containsColon(s) || containsScope(s))
}

func containsColon(s string) bool {
	for _, c := range s {
		if c == ':' {
			return true
		}
	}
	return false
}
func containsScope(s string) bool {
	for _, c := range s {
		if c == '@' {
			return true
		}
	}
	return false
}

func walk(rc *tool.RunContext, dir, prefix string, depth int, o walkOpts, c *counter) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// Filter, then render.
	var shown []os.DirEntry
	for _, e := range entries {
		name := e.Name()
		if !o.all && len(name) > 0 && name[0] == '.' {
			continue
		}
		full := filepath.Join(dir, name)
		if o.matcher.Skip(full, e.IsDir()) {
			continue
		}
		if o.dirsOnly && !e.IsDir() {
			continue
		}
		shown = append(shown, e)
	}
	sort.Slice(shown, func(i, j int) bool { return shown[i].Name() < shown[j].Name() })

	for i, e := range shown {
		last := i == len(shown)-1
		connector, childPrefix := "├── ", "│   "
		if last {
			connector, childPrefix = "└── ", "    "
		}
		fmt.Fprintf(rc.Out, "%s%s%s\n", prefix, connector, e.Name())
		if e.IsDir() {
			c.dirs++
			if o.level <= 0 || depth < o.level {
				_ = walk(rc, filepath.Join(dir, e.Name()), prefix+childPrefix, depth+1, o, c)
			}
		} else {
			c.files++
		}
	}
	return nil
}
