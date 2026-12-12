package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Expectations follow git(1) OPTIONS (-c) and git-config(1)
// CONFIGURATION FILE: https://git-scm.com/docs/git#Documentation/git.txt--cltnamegtltvaluegt
// Raw --get prints an empty line for both a valueless key and an empty value.
func TestExecGlobalConfig(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Exec(ctx, dir, []string{"init", "-q"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigSet(dir, "test.value", "disk", false, false); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		want string
		code int
	}{
		{"override", []string{"-c", "test.value=command", "config", "--get", "test.value"}, "command\n", 0},
		{"last wins and case folding", []string{"-c", "TEST.Value=first", "-ctest.VALUE=last", "config", "TeSt.VaLuE"}, "last\n", 0},
		{"equals preserved", []string{"-c", "test.value=a=b=c", "config", "test.value"}, "a=b=c\n", 0},
		{"empty", []string{"-c", "test.value=", "config", "test.value"}, "\n", 0},
		{"implicit true raw value", []string{"-c", "test.value", "config", "test.value"}, "\n", 0},
		{"subsection preserved", []string{"-c", "test.Mixed.Value=yes", "config", "TEST.Mixed.value"}, "yes\n", 0},
		{"subsection case sensitive", []string{"-c", "test.Mixed.Value=yes", "config", "test.mixed.value"}, "", 1},
		{"interleaved globals", []string{"-c", "test.value=yes", "-C", dir, "--no-pager", "config", "test.value"}, "yes\n", 0},
		{"no leak", []string{"config", "test.value"}, "disk\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Exec(ctx, dir, tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if got.ExitCode != tt.code || got.Stdout != tt.want {
				t.Fatalf("got %+v, want code %d stdout %q", got, tt.code, tt.want)
			}
		})
	}
	after, err := os.ReadFile(filepath.Join(dir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("-c changed repository config")
	}
	parent := WithConfigOverrides(ctx, map[string]string{"test.value": "parent", "test.other": "retained"})
	got, err := Exec(parent, dir, []string{"-c", "test.value=child", "config", "test.value"})
	if err != nil || got.Stdout != "child\n" {
		t.Fatalf("child: %+v, %v", got, err)
	}
	if ConfigOverridesFromContext(parent)["test.value"] != "parent" {
		t.Fatal("mutated parent context")
	}
	got, err = Exec(parent, dir, []string{"-c", "test.value=child", "config", "test.other"})
	if err != nil || got.Stdout != "retained\n" {
		t.Fatalf("inherited: %+v, %v", got, err)
	}
}

func TestExecGlobalConfigInvalid(t *testing.T) {
	for _, key := range []string{"", "badformat", ".name=x", "section.=x", "section.1name=x", "section.bad_name=x", "bad section.name=x"} {
		t.Run(key, func(t *testing.T) {
			got, err := Exec(context.Background(), t.TempDir(), []string{"-c", key, "status"})
			if err != nil || got == nil || got.ExitCode != 128 || got.Stderr == "" {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
	got, err := Exec(context.Background(), "", []string{"-c"})
	if err != nil || got.ExitCode != 129 {
		t.Fatalf("missing argument: %+v, %v", got, err)
	}
}

func TestExecLogWithSignatureConfig(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Tester", "-c", "user.email=test@example.test", "commit", "--allow-empty", "-m", "stamp"}} {
		got, err := Exec(ctx, dir, args)
		if err != nil || got.ExitCode != 0 {
			t.Fatalf("%v: %+v, %v", args, got, err)
		}
	}
	// %ct is covered by the separate log-format story; this pins -c dispatch
	// without depending on that change or a host Git fallback.
	plain, err := Exec(ctx, dir, []string{"log", "-1", "--format=%H"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Exec(ctx, dir, []string{"-c", "log.showsignature=false", "log", "-1", "--format=%H"})
	if err != nil || got.ExitCode != 0 || got.Stdout != plain.Stdout || len(got.Stdout) != 41 {
		t.Fatalf("log -c: %+v, %v; plain %+v", got, err, plain)
	}
}
