package bus

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func runDirectMCPParentServerHelper() {
	childExe := os.Getenv("TEST_DIRECT_MCP_CHILD_EXE")
	cmd := exec.Command(childExe, "-test.run=^TestDirectMCPParentSymlink$")
	cmd.Env = append(os.Environ(), "TEST_DIRECT_MCP_PARENT_ROLE="+os.Getenv("TEST_DIRECT_MCP_CHILD_ROLE"))
	out, err := cmd.CombinedOutput()
	os.Stdout.Write(out)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
	os.Exit(0)
}

func TestDirectMCPParentSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("DirectMCPParent uses Unix processCommand")
	}
	switch os.Getenv("TEST_DIRECT_MCP_PARENT_ROLE") {
	case "child-yes":
		if !MCPAncestor() {
			t.Fatal("MCP server ancestor was not detected")
		}
		if !DirectMCPParent() {
			t.Fatal("DirectMCPParent was false when server ran through a symlink and child ran by real path")
		}
		return
	case "child-no":
		if MCPAncestor() {
			t.Fatal("non-server ancestor was detected as MCP")
		}
		if DirectMCPParent() {
			t.Fatal("DirectMCPParent was true when parent was not mcp serve")
		}
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	realSelf, err := filepath.EvalSymlinks(self)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "bashy-link")
	if err := os.Symlink(realSelf, link); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		role string
	}{
		{[]string{"mcp", "serve"}, "child-yes"},
		{[]string{"mcp", "tools"}, "child-no"},
	} {
		cmd := exec.CommandContext(t.Context(), link, tc.args...)
		cmd.Env = append(os.Environ(),
			"TEST_DIRECT_MCP_PARENT_ROLE=server",
			"TEST_DIRECT_MCP_CHILD_EXE="+realSelf,
			"TEST_DIRECT_MCP_CHILD_ROLE="+tc.role,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v (%s): %v\n%s", tc.args, tc.role, err, out)
		}
	}
}
