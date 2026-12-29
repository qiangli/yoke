package git

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
)

func nativeForEachRef(_ context.Context, dir string, args []string) (*ExecResult, error) {
	format, count := "%(objectname) %(objecttype)\t%(refname)", 0
	var patterns, keys []string
	end := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !end && arg == "--" {
			end = true
			continue
		}
		if end || !strings.HasPrefix(arg, "-") {
			patterns = append(patterns, arg)
			continue
		}
		option, value, assigned := strings.Cut(arg, "=")
		if !assigned && (option == "--format" || option == "--sort" || option == "--count") && i+1 < len(args) {
			i++
			value, assigned = args[i], true
		}
		if !assigned {
			return nil, ErrUnsupported
		}
		switch option {
		case "--format":
			format = value
		case "--sort":
			key := strings.TrimPrefix(value, "-")
			if !slices.Contains([]string{"refname", "refname:short", "objectname", "objecttype", "subject"}, key) {
				return nil, ErrUnsupported
			}
			keys = append(keys, value)
		case "--count":
			var err error
			count, err = strconv.Atoi(value)
			if err != nil || count < 0 {
				return nil, ErrUnsupported
			}
		default:
			return nil, ErrUnsupported
		}
	}

	if _, err := branchFormat(nil, nil, "", false, format); err != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: unsupported ref format\n"}, nil
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}
	type row struct {
		name, text string
		keys       []string
	}
	var rows []row
	var missing *ExecResult
	head, _ := repo.Head()
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().String()
		if !strings.HasPrefix(name, "refs/") || len(patterns) != 0 && !slices.ContainsFunc(patterns, func(p string) bool {
			return name == p || strings.HasPrefix(name, strings.TrimSuffix(p, "/")+"/") || ignoreGlob(strings.Split(p, "/"), strings.Split(name, "/"), false)
		}) {
			return nil
		}
		var symref plumbing.ReferenceName
		if ref.Type() == plumbing.SymbolicReference {
			symref = ref.Target()
			resolved, err := repo.Reference(ref.Name(), true)
			if errors.Is(err, plumbing.ErrReferenceNotFound) {
				return nil
			}
			if err != nil {
				return ErrUnsupported
			}
			ref = plumbing.NewHashReference(ref.Name(), resolved.Hash())
		}
		current := head != nil && head.Name() == ref.Name()
		text, err := branchFormat(repo, ref, symref, current, format)
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			missing = &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: missing object %s for %s\n", ref.Hash(), name)}
		}
		if err != nil {
			return err
		}
		r := row{name: name, text: text}
		for _, key := range keys {
			v, err := branchFormat(repo, ref, symref, current, "%("+strings.TrimPrefix(key, "-")+")")
			if err != nil {
				return err
			}
			r.keys = append(r.keys, v)
		}
		rows = append(rows, r)
		return nil
	})
	if missing != nil {
		return missing, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool {
		for k := len(keys) - 1; k >= 0; k-- {
			if a, b := rows[i].keys[k], rows[j].keys[k]; a != b {
				if strings.HasPrefix(keys[k], "-") {
					return a > b
				}
				return a < b
			}
		}
		return rows[i].name < rows[j].name
	})
	var out strings.Builder
	for i, row := range rows {
		if count > 0 && i == count {
			break
		}
		fmt.Fprintln(&out, row.text)
	}
	return &ExecResult{Stdout: out.String()}, nil
}
