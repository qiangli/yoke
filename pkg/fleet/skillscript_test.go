package fleet

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteSkillEntryUnpacksSkillScript(t *testing.T) {
	dir := t.TempDir()
	script := "#!/usr/bin/env -S bashy --bashsharp\n~~~skill as guide\n---\nname: rel\n---\n# guide\n```sh\nrel gate\n```\n~~~\necho run\n"
	if err := writeSkillEntry(dir, "rel", []byte(script)); err != nil {
		t.Fatal(err)
	}
	guide, _ := os.ReadFile(filepath.Join(dir, "rel", "SKILL.md"))
	if string(guide) != "---\nname: rel\n---\n# guide\n```sh\nrel gate\n```\n" {
		t.Fatalf("SKILL.md = %q", guide)
	}
	st, err := os.Stat(filepath.Join(dir, "rel", "rel.bsh"))
	if err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("rel.bsh missing or not executable: %v", err)
	}
	if err := writeSkillEntry(dir, "plain", []byte("---\nname: plain\n---\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "plain", "plain.bsh")); err == nil {
		t.Fatal("plain SKILL.md grew a .bsh")
	}
}
