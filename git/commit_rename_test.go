package git

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runRealGitInTemp(t *testing.T, dir string, args ...string) string {
	t.Helper()
	gitBin := "/usr/bin/git"
	if _, err := os.Stat(gitBin); err != nil {
		p, lerr := exec.LookPath("git")
		if lerr != nil {
			t.Fatalf("real git unavailable: %v", lerr)
		}
		gitBin = p
	}
	cmd := exec.Command(gitBin, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + dir,
		"PATH=/usr/bin:/bin",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"LC_ALL=C",
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("real git %v failed: %v\n%s", args, err, errb.String())
	}
	return out.String()
}

func setDeterministicCommitEnv(t *testing.T) {
	t.Helper()
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}
}

func TestCommitRenameSummaryMatchesGit(t *testing.T) {
	setDeterministicCommitEnv(t)

	type renameCase struct {
		name       string
		setup      func(t *testing.T, dir string)
		stage      func(t *testing.T, dir string)
		commitArgs []string
		wantTail   string
	}

	cases := []renameCase{
		{
			name: "plain_rename",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "old.txt", "alpha\nbeta\ngamma\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "old.txt", "new.txt")
			},
			commitArgs: []string{"commit", "-m", "plain rename"},
			wantTail: " 1 file changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename old.txt => new.txt (100%)\n",
		},
		{
			name: "rename_with_changed_content",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "old.txt", "line1\nline2\nline3\nline4\nline5\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "old.txt", "new.txt")
				write(t, dir, "new.txt", "line1\nline2\nline3\nline4\nchanged5\nextra6\n")
				mustExec(t, dir, "add", "new.txt")
			},
			commitArgs: []string{"commit", "-m", "changed rename"},
			wantTail: " 1 file changed, 2 insertions(+), 1 deletion(-)\n" +
				" rename old.txt => new.txt (60%)\n",
		},
		{
			name: "rename_with_changed_content_no_trailing_newline_and_mode_change",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "s.sh", "01234\nabcdefghij")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "s.sh", "t.sh")
				write(t, dir, "t.sh", "XXXXX\nabcdefghij")
				if err := os.Chmod(filepath.Join(dir, "t.sh"), 0o755); err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "add", "t.sh")
			},
			commitArgs: []string{"commit", "-m", "no-nl chmod rename"},
			wantTail: " 1 file changed, 1 insertion(+), 1 deletion(-)\n" +
				" rename s.sh => t.sh (62%)\n" +
				" mode change 100644 => 100755\n",
		},
		{
			name: "rename_binary_exact_and_modified",
			setup: func(t *testing.T, dir string) {
				exact := append(bytes.Repeat([]byte("abcdef01"), 40), 0, 1, 2, 3)
				mod := append(bytes.Repeat([]byte("0123456789abcdef\n"), 30), 0, 'A', 'B', 'C')
				if err := os.WriteFile(filepath.Join(dir, "exact.bin"), exact, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "mod.bin"), mod, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "exact.bin", "exact2.bin")
				orig, err := os.ReadFile(filepath.Join(dir, "mod.bin"))
				if err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "mv", "mod.bin", "mod2.bin")
				updated := append(slices.Clone(orig[:len(orig)-3]), 'X', 'Y', 'Z')
				if err := os.WriteFile(filepath.Join(dir, "mod2.bin"), updated, 0o644); err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "add", "mod2.bin")
			},
			commitArgs: []string{"commit", "-m", "binary renames"},
			wantTail: " 2 files changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename exact.bin => exact2.bin (100%)\n" +
				" rename mod.bin => mod2.bin (99%)\n",
		},
		{
			name: "rename_into_another_folder_forms",
			setup: func(t *testing.T, dir string) {
				for _, p := range []string{
					"a.txt",
					"b.txt",
					"sub/up.txt",
					"dir1/same.txt",
					"p/dir1/same.txt",
					"p/down.txt",
					"p/sub/up2.txt",
					"dir1/x.txt",
					"a/b/c.txt",
				} {
					write(t, dir, p, "unique content for "+p+" "+strings.Repeat("x", 40)+"\n")
				}
			},
			stage: func(t *testing.T, dir string) {
				for _, mv := range [][2]string{
					{"a.txt", "sub1/a.txt"},
					{"b.txt", "sub1/b_new.txt"},
					{"sub/up.txt", "up.txt"},
					{"dir1/same.txt", "dir2/same.txt"},
					{"p/dir1/same.txt", "p/dir2/same.txt"},
					{"p/down.txt", "p/sub/down.txt"},
					{"p/sub/up2.txt", "p/up2.txt"},
					{"dir1/x.txt", "dir1/y.txt"},
					{"a/b/c.txt", "x/a/b/c.txt"},
				} {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, mv[1])), 0o755); err != nil {
						t.Fatal(err)
					}
					mustExec(t, dir, "mv", mv[0], mv[1])
				}
			},
			commitArgs: []string{"commit", "-m", "folder renames"},
			wantTail: " 9 files changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename dir1/{x.txt => y.txt} (100%)\n" +
				" rename {dir1 => dir2}/same.txt (100%)\n" +
				" rename p/{dir1 => dir2}/same.txt (100%)\n" +
				" rename p/{ => sub}/down.txt (100%)\n" +
				" rename p/{sub => }/up2.txt (100%)\n" +
				" rename a.txt => sub1/a.txt (100%)\n" +
				" rename b.txt => sub1/b_new.txt (100%)\n" +
				" rename sub/up.txt => up.txt (100%)\n" +
				" rename {a => x/a}/b/c.txt (100%)\n",
		},
		{
			name: "folder_rename_with_identical_files",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "pkg1/a.txt", "identical\n")
				write(t, dir, "pkg1/b.txt", "identical\n")
				write(t, dir, "pkg1/sub1/leaf.txt", "identical\n")
				write(t, dir, "pkg1/sub2/leaf.txt", "identical\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "pkg1", "pkg2")
			},
			commitArgs: []string{"commit", "-m", "move whole folder"},
			wantTail: " 4 files changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename {pkg1 => pkg2}/a.txt (100%)\n" +
				" rename {pkg1 => pkg2}/b.txt (100%)\n" +
				" rename {pkg1 => pkg2}/sub1/leaf.txt (100%)\n" +
				" rename {pkg1 => pkg2}/sub2/leaf.txt (100%)\n",
		},
		{
			name: "file_replaced_by_folder",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "foo", "file to folder content "+strings.Repeat("a", 30)+"\n")
				write(t, dir, "p/same", "nested file to same leaf "+strings.Repeat("b", 30)+"\n")
				write(t, dir, "q/diff", "old file completely replaced\n")
			},
			stage: func(t *testing.T, dir string) {
				fooBody, err := os.ReadFile(filepath.Join(dir, "foo"))
				if err != nil {
					t.Fatal(err)
				}
				sameBody, err := os.ReadFile(filepath.Join(dir, "p", "same"))
				if err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "rm", "foo", "p/same", "q/diff")
				write(t, dir, "foo/bar", string(fooBody))
				write(t, dir, "p/same/same", string(sameBody))
				write(t, dir, "q/diff/new.txt", "unrelated new file in folder\n")
				mustExec(t, dir, "add", "foo/bar", "p/same/same", "q/diff/new.txt")
			},
			commitArgs: []string{"commit", "-m", "file replaced by folder"},
			wantTail: " 4 files changed, 1 insertion(+), 1 deletion(-)\n" +
				" rename foo => foo/bar (100%)\n" +
				" rename p/{ => same}/same (100%)\n" +
				" delete mode 100644 q/diff\n" +
				" create mode 100644 q/diff/new.txt\n",
		},
		{
			name: "folder_replaced_by_file",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "foo/bar", "folder to file content "+strings.Repeat("c", 30)+"\n")
				write(t, dir, "p/same/same", "nested folder to same leaf "+strings.Repeat("d", 30)+"\n")
				write(t, dir, "q/diff/old.txt", "old file inside folder\n")
			},
			stage: func(t *testing.T, dir string) {
				fooBody, err := os.ReadFile(filepath.Join(dir, "foo", "bar"))
				if err != nil {
					t.Fatal(err)
				}
				sameBody, err := os.ReadFile(filepath.Join(dir, "p", "same", "same"))
				if err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "rm", "-r", "foo", "p/same", "q/diff")
				write(t, dir, "foo", string(fooBody))
				write(t, dir, "p/same", string(sameBody))
				write(t, dir, "q/diff", "unrelated replacement file\n")
				mustExec(t, dir, "add", "foo", "p/same", "q/diff")
			},
			commitArgs: []string{"commit", "-m", "folder replaced by file"},
			wantTail: " 4 files changed, 1 insertion(+), 1 deletion(-)\n" +
				" rename foo/bar => foo (100%)\n" +
				" rename p/{same => }/same (100%)\n" +
				" create mode 100644 q/diff\n" +
				" delete mode 100644 q/diff/old.txt\n",
		},
		{
			name: "renamed_symlink",
			setup: func(t *testing.T, dir string) {
				if err := os.Symlink("some/target", filepath.Join(dir, "link1")); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(dir, "p"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../target2", filepath.Join(dir, "p", "nested_link")); err != nil {
					t.Fatal(err)
				}
				longTarget := "a/very/long/symlink/target/path/over/sixty/four/bytes/version1/end"
				if err := os.Symlink(longTarget, filepath.Join(dir, "changed_link1")); err != nil {
					t.Fatal(err)
				}
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "link1", "link2")
				if err := os.MkdirAll(filepath.Join(dir, "p", "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "mv", "p/nested_link", "p/sub/nested_link")
				mustExec(t, dir, "rm", "changed_link1")
				longTarget2 := "a/very/long/symlink/target/path/over/sixty/four/bytes/version2/end"
				if err := os.Symlink(longTarget2, filepath.Join(dir, "changed_link2")); err != nil {
					t.Fatal(err)
				}
				mustExec(t, dir, "add", "changed_link2")
			},
			commitArgs: []string{"commit", "-m", "renamed links"},
			wantTail: " 4 files changed, 1 insertion(+), 1 deletion(-)\n" +
				" delete mode 120000 changed_link1\n" +
				" create mode 120000 changed_link2\n" +
				" rename link1 => link2 (100%)\n" +
				" rename p/{ => sub}/nested_link (100%)\n",
		},
		{
			name: "commit_all_and_pathspec_with_rename",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "keep.txt", "before\n")
				write(t, dir, "src.txt", "renamed via pathspec or -a\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "src.txt", "dst.txt")
				write(t, dir, "keep.txt", "after\n")
			},
			commitArgs: []string{"commit", "-a", "-m", "commit all with rename"},
			wantTail: " 2 files changed, 1 insertion(+), 1 deletion(-)\n" +
				" rename src.txt => dst.txt (100%)\n",
		},
		{
			name: "commit_only_paths_with_rename",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "other.txt", "untouched\n")
				write(t, dir, "src.txt", "only pathspec rename\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "src.txt", "dst.txt")
				write(t, dir, "other.txt", "dirty unstaged\n")
			},
			commitArgs: []string{"commit", "-m", "pathspec rename", "--", "src.txt", "dst.txt"},
			wantTail: " 1 file changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename src.txt => dst.txt (100%)\n",
		},
		{
			name: "quoted_and_unquoted_non_ascii_rename",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "utf/café1.txt", "accented file "+strings.Repeat("u", 30)+"\n")
				write(t, dir, "sp dir/one file.txt", "spaced file "+strings.Repeat("s", 30)+"\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "utf/café1.txt", "utf/café2.txt")
				mustExec(t, dir, "mv", "sp dir/one file.txt", "sp dir/two file.txt")
			},
			commitArgs: []string{"commit", "-m", "quoted rename"},
			wantTail: " 2 files changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename sp dir/{one file.txt => two file.txt} (100%)\n" +
				" rename \"utf/caf\\303\\2511.txt\" => \"utf/caf\\303\\2512.txt\" (100%)\n",
		},
		{
			name: "quotepath_false_non_ascii_rename",
			setup: func(t *testing.T, dir string) {
				if _, err := ConfigSet(dir, "core.quotePath", "false", false, false); err != nil {
					t.Fatal(err)
				}
				write(t, dir, "utf/café1.txt", "accented unquoted "+strings.Repeat("v", 30)+"\n")
			},
			stage: func(t *testing.T, dir string) {
				mustExec(t, dir, "mv", "utf/café1.txt", "utf/café2.txt")
			},
			commitArgs: []string{"commit", "-m", "quotepath false rename"},
			wantTail: " 1 file changed, 0 insertions(+), 0 deletions(-)\n" +
				" rename utf/{café1.txt => café2.txt} (100%)\n",
		},
		{
			name: "amend_with_rename",
			setup: func(t *testing.T, dir string) {
				write(t, dir, "base.txt", "initial\n")
				write(t, dir, "before.txt", "to be renamed in amend\n")
			},
			stage: func(t *testing.T, dir string) {
				write(t, dir, "base.txt", "amended\n")
				mustExec(t, dir, "add", "base.txt")
				mustExec(t, dir, "commit", "-q", "-m", "second")
				mustExec(t, dir, "mv", "before.txt", "after.txt")
			},
			commitArgs: []string{"commit", "--amend", "--reset-author", "-m", "second amended with rename"},
			wantTail: " 2 files changed, 1 insertion(+), 1 deletion(-)\n" +
				" rename before.txt => after.txt (100%)\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build := func() string {
				dir := t.TempDir()
				if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
					t.Fatal(err)
				}
				tc.setup(t, dir)
				mustExec(t, dir, "add", "-A")
				mustExec(t, dir, "commit", "-q", "-m", "base")
				tc.stage(t, dir)
				return dir
			}

			engineDir := build()
			res, err := Exec(context.Background(), engineDir, tc.commitArgs)
			if err != nil || res == nil || res.ExitCode != 0 {
				t.Fatalf("native %v failed: res=%+v err=%v", tc.commitArgs, res, err)
			}
			if !strings.HasSuffix(res.Stdout, tc.wantTail) {
				t.Fatalf("native commit summary mismatch:\ngot:\n%s\nwant suffix:\n%s", res.Stdout, tc.wantTail)
			}

			hostDir := build()
			wantOut := runRealGitInTemp(t, hostDir, tc.commitArgs...)
			if res.Stdout != wantOut {
				t.Fatalf("commit stdout differs from real git:\nnative:\n%s\nreal git:\n%s", res.Stdout, wantOut)
			}
			if gotTree, wantTree := runRealGitInTemp(t, engineDir, "ls-tree", "-r", "HEAD"), runRealGitInTemp(t, hostDir, "ls-tree", "-r", "HEAD"); gotTree != wantTree {
				t.Fatalf("HEAD tree differs:\nnative:\n%s\nreal git:\n%s", gotTree, wantTree)
			}
			if gotStatus, wantStatus := runRealGitInTemp(t, engineDir, "status", "--porcelain"), runRealGitInTemp(t, hostDir, "status", "--porcelain"); gotStatus != wantStatus {
				t.Fatalf("post-commit status differs:\nnative: %q\nreal git: %q", gotStatus, wantStatus)
			}
		})
	}
}

func TestCommitAmbiguousRenameRefusesCleanlyBeforeWrite(t *testing.T) {
	setDeterministicCommitEnv(t)
	dir := t.TempDir()
	if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, dir, map[string]string{
		"orig.txt": "identical ambiguous body\n",
	}, "base")

	mustExec(t, dir, "rm", "orig.txt")
	write(t, dir, "copy1.txt", "identical ambiguous body\n")
	write(t, dir, "copy2.txt", "identical ambiguous body\n")
	mustExec(t, dir, "add", "copy1.txt", "copy2.txt")

	beforeObjs := listGitObjects(t, dir)
	beforeIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	beforeHead, err := os.ReadFile(filepath.Join(dir, ".git", "refs", "heads", "main"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = Exec(context.Background(), dir, []string{"commit", "-m", "ambiguous rename"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got err=%v, want ErrUnsupported", err)
	}
	if got := listGitObjects(t, dir); !slices.Equal(got, beforeObjs) {
		t.Fatalf("refused commit wrote objects: before=%v after=%v", beforeObjs, got)
	}
	if afterIdx, rerr := os.ReadFile(filepath.Join(dir, ".git", "index")); rerr != nil || !bytes.Equal(beforeIdx, afterIdx) {
		t.Fatalf("refused commit modified .git/index")
	}
	if afterHead, rerr := os.ReadFile(filepath.Join(dir, ".git", "refs", "heads", "main")); rerr != nil || !bytes.Equal(beforeHead, afterHead) {
		t.Fatalf("refused commit modified HEAD branch ref")
	}
}
