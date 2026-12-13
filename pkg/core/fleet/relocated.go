package fleet

import (
	"os"
	"path/filepath"
	"strings"
)

// followRelocated maps an absolute path inside a flat source checkout
// ($BASHY_HOME/src/<name>/...) that has since moved to the per-host layout
// (src/<host>/<org>/<repo>) onto its new location. It reads the relocation
// record the move leaves at src/.relocated/<name> (yoke pkg/src/home), so a
// command registered against the old checkout keeps running after an upgrade.
// Any other path is returned unchanged.
func followRelocated(p string) string {
	if !filepath.IsAbs(p) {
		return p
	}
	clean := filepath.Clean(p)
	for flat := clean; ; {
		parent := filepath.Dir(flat)
		if parent == flat {
			return p
		}
		if filepath.Base(parent) == "src" {
			return relocatedUnder(parent, flat, clean, p)
		}
		flat = parent
	}
}

func relocatedUnder(root, flat, clean, orig string) string {
	if _, err := os.Lstat(flat); !os.IsNotExist(err) {
		return orig
	}
	raw, err := os.ReadFile(filepath.Join(root, ".relocated", filepath.Base(flat)))
	if err != nil {
		return orig
	}
	rel := strings.TrimSpace(string(raw))
	local, err := filepath.Localize(rel)
	if err != nil || !strings.Contains(rel, "/") {
		return orig
	}
	dest := filepath.Join(root, local)
	if info, err := os.Lstat(filepath.Join(dest, ".git")); err != nil || !info.IsDir() {
		return orig
	}
	tail, err := filepath.Rel(flat, clean)
	if err != nil {
		return orig
	}
	return filepath.Join(dest, tail)
}
