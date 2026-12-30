package fleet

import (
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func TestFirstYokePack(t *testing.T) {
	root, err := os.MkdirTemp(os.Getenv("HOME"), ".first-pack-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	t.Setenv("BASHY_HOME", root)
	p := PackStore{}
	for _, bad := range []string{"", "1234"} {
		if p.InstallFirst(bad) == nil || p.Packs("")[0].Version != "" {
			t.Fatal("accepted missing or damaged pack")
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(emptyPack))
	if err := p.InstallFirst(digest); err != nil {
		t.Fatal(err)
	}
	if st := p.Packs("")[0]; st.Version != PackFloor || st.Problem != "" || len(st.Names) != 0 {
		t.Fatal(st)
	}
	if err := p.Undo(); err != nil {
		t.Fatal(err)
	}
	if err := p.InstallFirst(digest); err != nil || p.Packs("")[0].Version != "" {
		t.Fatalf("reinstall reversed undo: %v", err)
	}
}
