package home

import (
	"path/filepath"
	"strings"
)

// Repos are bashy's own source repositories: short name to canonical remote.
// pkg/src fetches these and no others.
var Repos = map[string]string{
	"yoke":        "https://github.com/qiangli/yoke",
	"bashy":       "https://github.com/qiangli/bashy",
	"outpost":     "https://github.com/qiangli/outpost",
	"coreutils":   "https://github.com/qiangli/coreutils",
	"sh":          "https://github.com/qiangli/bash",
	"filebrowser": "https://github.com/qiangli/filebrowser-quantum",
}

// DhntBashyCheckout is the umbrella checkout's path under src/.
const DhntBashyCheckout = "github.com/dhnt/bashy"

// InBashySource reports whether dir is one of bashy's own checkouts under
// $BASHY_HOME/src, or a folder inside one. The person's own projects also
// live under src/ (src/local/<name>, src/<host>/<owner>/<repo>) and are not.
func InBashySource(dir string) bool {
	rel, err := filepath.Rel(realPath(filepath.Join(Home(), "src")), realPath(dir))
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if _, ok := Repos[parts[0]]; ok {
		return true // the flat layout of earlier releases
	}
	if len(parts) < 3 {
		return false
	}
	return IsBashyRepo(strings.Join(parts[:3], "/"))
}

// IsBashyRepo reports whether path, host/owner/repo, is one of bashy's own
// repositories.
func IsBashyRepo(path string) bool {
	for _, remote := range Repos {
		if remote == "https://"+path {
			return true
		}
	}
	return path == DhntBashyCheckout
}

func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}
