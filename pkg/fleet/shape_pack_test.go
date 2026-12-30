package fleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalMessageSwitch(t *testing.T) {
	home, err := os.MkdirTemp(os.Getenv("HOME"), ".pack-home-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("BASHY_HOME", home)
	p := PackStore{Reserved: func(string) bool { return false }}
	if err := p.InstallFirst("3dbbc4f85cd8608d69913e1aab1af19adf08cfb674ac8801b89c5895e0c6f40a"); err != nil {
		t.Fatal(err)
	}
	rev := strings.Repeat("a", 40)
	file := filepath.Join(home, "candidate")
	if err := os.WriteFile(file, []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	denied := PackStore{Reserved: func(s string) bool { return s == "mb" }}
	if denied.InstallMessageShape(rev, file) == nil || p.InstallMessageShape(rev, file+".missing") == nil || p.InstallMessageShape("../bad", file) == nil {
		t.Fatal("accepted invalid input")
	}
	if got := p.Packs("")[0]; got.Version != PackFloor || got.Problem != "" {
		t.Fatal(got)
	}
	if err := p.InstallMessageShape(rev, file); err != nil {
		t.Fatal(err)
	}
	if err := p.UndoMessageShape(strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	if got := p.Packs("")[0]; got.Version != shapeVersion(rev) || got.Problem != "" || strings.Join(got.Names, ",") != "mb,inbox" {
		t.Fatal(got)
	}
	if err := p.Undo(); err != nil {
		t.Fatal(err)
	}
	if err := p.UndoMessageShape(rev); err != nil {
		t.Fatal(err)
	}
	if got := p.Packs("")[0]; got.Version != PackFloor || got.Problem != "" {
		t.Fatal(got)
	}
}
