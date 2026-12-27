//go:build !windows

package coord

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestClaimCommandHelper is `bashy claim` as a process of its own.
func TestClaimCommandHelper(t *testing.T) {
	args, ok := os.LookupEnv("CLAIM_COMMAND_HELPER")
	if !ok {
		return
	}
	cmd := NewClaimCmd(func() []string { return nil })
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(strings.Split(args, "|"))
	err := cmd.Execute()
	var exit *exec.ExitError
	var own interface{ ExitCode() int }
	switch {
	case errors.As(err, &exit):
		os.Exit(exit.ExitCode())
	case errors.As(err, &own):
		os.Exit(own.ExitCode())
	case err != nil:
		os.Exit(1)
	}
	os.Exit(0)
}

func TestClaimInsideItself(t *testing.T) {
	const sh = "/bin/sh" // not one that PATH may name in its place
	if _, err := os.Stat(sh); err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	command := "#!/bin/sh\nIFS='|'\nCLAIM_COMMAND_HELPER=\"$*\" exec '" + os.Args[0] + "' -test.run='^TestClaimCommandHelper$'\n"
	if err := os.WriteFile(filepath.Join(dir, "holding"), []byte(command), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, inner, want string }{
		{"the same name", "holding path:/w/x --wait 3s -- /bin/sh -c 'echo ran; exit 4'; echo status $?", "ran\nstatus 4\n"},
		{"the outer status", "exit 37", ""},
		{"deeper", "holding path:/w/y -- /bin/sh -c 'holding path:/w/x -- holding path:/w/y -- echo ran'; echo status $?", "ran\nstatus 0\n"},
		{"the outer hold stays", "holding path:/w/x -- true; unset BASHY_CLAIMS_AROUND; holding path:/w/x -- echo ran 2>/dev/null; echo status $?", "status 9\n"},
		{"a mark of another hold", "BASHY_CLAIMS_AROUND='1 1 path:/w/x' holding path:/w/x -- echo ran 2>/dev/null; echo status $?", "status 9\n"},
		{"a mark made from the ledger", `set -- $(sed -n 's/.*"pid": *\([0-9]*\).*/\1/p; s/.*"epoch": *\([0-9]*\).*/\1/p' "$BASHY_COORD_DIR"/claim-path-*.json | sort -rn); [ $# = 2 ] || echo "no ledger: $*"; for m in "$1 $2 path:/w/x" "x $1 $2 path:/w/x"; do BASHY_CLAIMS_AROUND="$m" holding path:/w/x -- echo ran 2>/dev/null; echo status $?; done`, "status 9\nstatus 9\n"},
		{name: "after the hold"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ledger := t.TempDir()
			script := filepath.Join(t.TempDir(), "inner.sh")
			if err := os.WriteFile(script, []byte(c.inner+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			outer := exec.Command(sh, "-c", "holding path:/w/x -- /bin/sh '"+script+"'")
			if c.name == "after the hold" {
				note := script + ".out"
				if err := os.WriteFile(script, []byte("(sleep 0.7; holding path:/w/x -- echo ran >'"+note+"' 2>&1) >/dev/null 2>&1 &\necho started\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				outer = exec.Command(sh, "-c", "holding path:/w/x -- /bin/sh '"+script+"'; BASHY_EPISODE=other holding path:/w/x -- sleep 1.2; sleep 0.2; cat '"+note+"'")
			}
			outer.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "BASHY_COORD_DIR="+ledger, "BASHY_AGENT_ID=claim-a", EpisodeEnv+"=ep-a", claimsAroundEnv+"=")
			out, err := outer.CombinedOutput()
			var exit *exec.ExitError
			if c.name == "the outer status" && (!errors.As(err, &exit) || exit.ExitCode() != 37) {
				t.Errorf("the claim ended with %v", err)
			}
			if c.name == "after the hold" {
				if !strings.HasPrefix(string(out), "started\n") || strings.Contains(string(out), "ran\n") || !strings.Contains(string(out), "path:/w/x") {
					t.Errorf("a command that outlived the hold ran beside another holder:\n%s", out)
				}
				return
			}
			if string(out) != c.want {
				t.Errorf("got %q, want %q", out, c.want)
			}
		})
	}
}

// Work that asked for the hold again keeps it when the outer command has ended.
func TestClaimLastsForNestedWork(t *testing.T) {
	dir, ledger := t.TempDir(), t.TempDir()
	command := "#!/bin/sh\nIFS='|'\nCLAIM_COMMAND_HELPER=\"$*\" exec '" + os.Args[0] + "' -test.run='^TestClaimCommandHelper$'\n"
	if err := os.WriteFile(filepath.Join(dir, "holding"), []byte(command), 0o700); err != nil {
		t.Fatal(err)
	}
	script := `holding path:/w/x -- /bin/sh -c 'holding path:/w/x -- /bin/sh -c "echo in >> log; touch started; sleep 1; echo out >> log" >/dev/null 2>&1 & until [ -e started ]; do sleep 0.05; done' &
until [ -e started ]; do sleep 0.05; done
BASHY_EPISODE=other holding path:/w/x --wait 20s -- /bin/sh -c 'echo other >> log'
wait
cat log; ls "$BASHY_COORD_DIR" | grep within`
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "BASHY_COORD_DIR="+ledger, "BASHY_AGENT_ID=claim-a", EpisodeEnv+"=ep-a", claimsAroundEnv+"=")
	out, _ := cmd.Output()
	if string(out) != "in\nout\nother\n" {
		t.Errorf("got %q", out)
	}
}

// What a killed hold left is removed, and nothing else that lies there.
func TestOpenAroundCleansItsOwn(t *testing.T) {
	ledger := t.TempDir()
	stale, other, like := aroundDir(ledger, "stale"), filepath.Join(ledger, aroundPrefix+"results"), aroundDir(ledger, "like")
	for dir, file := range map[string]string{stale: "hold", other: "hold", like: "notes"} {
		if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, file), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	a, err := openAround(ledger, &Claim{PID: os.Getpid(), Epoch: 1, Resource: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("a stale folder is left")
	}
	if err := a.close(t.Context(), os.Stderr, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.dir); err == nil {
		t.Error("the folder is left after the hold")
	}
	for _, dir := range []string{other, like} {
		if _, err := os.Stat(dir); err != nil {
			t.Error("a folder of somebody else is gone")
		}
	}
}
