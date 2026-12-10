package telemetry

import (
	"os"
	"os/exec"
	"testing"
)

// TestPackageBuildsForAIX compiles this package for aix/ppc64.
//
// The package claims aix support — invocation_aix.go and stage_aix.go exist for
// exactly that — and pkg/binmgr imports it, so every aix build of the hub goes
// through here. It did not compile: safeCommand (command_name.go) and
// ReadHistory (history.go) are portable and call looksLikeSecretValue,
// allowedVerb, allowedStage and allowedDoor, which were declared only in files
// constrained `!aix` (exec.go, invocation.go, stage.go). Nothing that runs on
// darwin, linux or windows can see that, because a constraint only removes
// files for the target it names. Hence a real cross-compile, not an assertion
// about file names: it catches the next symbol stranded the same way too.
func TestPackageBuildsForAIX(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not on PATH: %v", err)
	}
	cmd := exec.Command(goBin, "build", ".")
	cmd.Env = append(os.Environ(), "GOOS=aix", "GOARCH=ppc64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pkg/telemetry does not compile for aix/ppc64 (%v):\n%s\n"+
			"A symbol used by a portable file is declared only in a file constrained `!aix`. "+
			"Declare it in an untagged file (the pure predicates live in vocab.go) or add it to the matching *_aix.go, "+
			"then run: GOOS=aix GOARCH=ppc64 go build ./pkg/telemetry", err, out)
	}
}
