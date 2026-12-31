//go:build linux || darwin

package bus

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const proofChild = "TEST_GATEWAY_PROOF_CHILD"

// The child half: believe descriptor 3 only by the parent's proof.
func TestGatewayProofChild(t *testing.T) {
	if os.Getenv(proofChild) == "" {
		t.Skip("child half of TestGatewayRecordNeedsParentProof")
	}
	r, ok := ProveGatewayParent(os.NewFile(3, "record"), true)
	data, _ := json.Marshal(r)
	fmt.Printf("%v %s\n", ok, data)
	os.Exit(0)
}

func TestGatewayRecordNeedsParentProof(t *testing.T) {
	record := GatewayRecord{Owner: "owner@example.test", Client: "Dots"}
	child := func(name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Env = append(os.Environ(), proofChild+"=1")
		return cmd
	}
	self := []string{"-test.run=^TestGatewayProofChild$"}

	// The parent that made the socket answers its own child.
	cmd := child(os.Args[0], self...)
	var out strings.Builder
	cmd.Stdout = &out
	offer, err := OfferGatewayRecord(cmd, record)
	if err != nil {
		t.Fatal(err)
	}
	if err := offer.Run(cmd); err != nil || !strings.HasPrefix(out.String(), "true ") || !strings.Contains(out.String(), record.Owner) {
		t.Fatalf("own child: %v %q", err, out.String())
	}

	// A pipe proves nothing: anyone can make one.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewEncoder(w).Encode(record)
	w.Close()
	cmd = child(os.Args[0], self...)
	cmd.ExtraFiles = []*os.File{r}
	got, err := cmd.Output()
	r.Close()
	if err != nil || !strings.HasPrefix(string(got), "false ") {
		t.Fatalf("pipe: %v %q", err, got)
	}

	// A socket made by someone other than the parent: a program in between
	// passes on what it was given.
	cmd = child("/bin/sh", append([]string{"-c", `"$0" "$@"; :`, os.Args[0]}, self...)...)
	out.Reset()
	cmd.Stdout = &out
	if offer, err = OfferGatewayRecord(cmd, record); err != nil {
		t.Fatal(err)
	}
	if err := offer.Run(cmd); err != nil || !strings.HasPrefix(out.String(), "false ") {
		t.Fatalf("passed on: %v %q", err, out.String())
	}
}

func TestGatewayParentShellName(t *testing.T) {
	for args, want := range map[string]bool{
		"bash mcp serve": true, "/tmp/x/sh gateway run": true, "-bash weave conduct": true, "BASH.EXE mcp serve": true,
		"bashy mcp serve": false, "/usr/local/bin/bashy gateway run": false, "": true,
	} {
		if got := shellInvoked(strings.Fields(args)); got != want {
			t.Errorf("%q: shell %v, want %v", args, got, want)
		}
	}
}
