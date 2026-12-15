//go:build darwin

package bus

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A vendor tool installed as versions/<number> has that number as its
// process name; the harness search must still find it by the name it was
// started as.
func TestAncestorNamedByInvokedName(t *testing.T) {
	if os.Getenv("BUS_ANCESTRY_CHILD") == "1" {
		if _, found := ancestorNamed("vendortool"); !found {
			os.Exit(3)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// sh -c started as "vendortool": its process name is sh.
	script := `"$0" -test.run '^TestAncestorNamedByInvokedName$'; exit $?`
	cmd := exec.Command("/bin/sh", "-c", script, self)
	cmd.Args[0] = "vendortool"
	cmd.Env = append(os.Environ(), "BUS_ANCESTRY_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child did not find its parent by invoked name: %v\n%s", err, out)
	}
	if name, ok := darwinInvokedName(os.Getpid()); !ok || filepath.Base(name) != filepath.Base(os.Args[0]) {
		t.Fatalf("darwinInvokedName = %q, %v; want %q", name, ok, os.Args[0])
	}
}
