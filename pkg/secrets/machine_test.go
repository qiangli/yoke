package secrets

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMachineOnlyOwnerTransfer(t *testing.T) {
	configureSecretsTestEnv(t)
	for _, k := range []string{"BASHY_PRINCIPAL", "BASHY_AGENT_ID", "BASHY_AGENT_BINDING"} {
		t.Setenv(k, "")
	}
	original := revealInteractive
	revealInteractive = func(io.Reader) bool { return true }
	t.Cleanup(func() { revealInteractive = original })
	fv := newFakeVault(t)
	exec := func(args ...string) {
		t.Helper()
		_, _, err := executeSecrets(t, fv.cfg(), nil, args...)
		if err != nil {
			t.Fatal(err)
		}
	}
	fv.data["before"] = "sensitive fixture"
	fv.data["ordinary"] = "unchanged"
	exec("machine-only", "before")
	exec("set", "--machine-only", "second", "sensitive fixture")
	for _, name := range []string{"before", "second"} {
		if !strings.HasPrefix(fv.data[name], machinePrefix) || strings.Contains(fv.data[name], "sensitive fixture") {
			t.Fatal("vault did not receive ciphertext")
		}
	}
	client, err := fv.cfg().Resolve()
	if err != nil {
		t.Fatal(err)
	}
	check := func(name, want string) {
		t.Helper()
		v, e := client.Get(name)
		if e != nil || v != want {
			t.Errorf("unexpected read for %s: %v", name, e)
		}
	}
	check("before", "sensitive fixture")
	fv.data["swapped"] = fv.data["before"]
	if _, e := client.Get("swapped"); e == nil {
		t.Fatal("accepted ciphertext under another name")
	}
	delete(fv.data, "swapped")
	path, _ := machinePath()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("key permissions")
	}
	backup := filepath.Join(t.TempDir(), "backup")
	exec("key", "export", backup)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, e := client.Get("before"); e == nil || !strings.Contains(e.Error(), "secret key import") {
		t.Fatalf("missing recovery instruction: %v", e)
	}
	path, _ = machinePath()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("read created key")
	}
	check("ordinary", "unchanged")
	exec("list")
	exec("key", "import", backup)
	exec("key", "import", backup)
	check("before", "sensitive fixture")
	check("second", "sensitive fixture")
}

func TestMachineOnlyBindings(t *testing.T) {
	configureSecretsTestEnv(t)
	sealed, err := sealMachine("a", "private")
	if err != nil {
		t.Fatal(err)
	}
	items := []Item{{Name: "a", Value: sealed}, {Name: "b", Value: "ordinary"}}
	bindings := []binding{{local: "A", ref: "a", isRef: true}, {local: "B", ref: "b", isRef: true}}
	var warnings strings.Builder
	opened, cache := openBindings(items, bindings, &warnings)
	if len(opened) != 2 || opened[0].Value != "private" || len(cache) != 1 || cache[0].Name != "b" {
		t.Fatal("incorrect online or cached values")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	opened, _ = openBindings(items, bindings, &warnings)
	if len(opened) != 1 || opened[0].Value != "ordinary" || !strings.Contains(warnings.String(), "key import") {
		t.Fatal("missing key should skip only the encrypted binding with recovery instructions")
	}
}

func TestMachineConcurrentFirstWrite(t *testing.T) {
	configureSecretsTestEnv(t)
	type result struct {
		value string
		err   error
	}
	results := make(chan result, 8)
	for range cap(results) {
		go func() { value, err := sealMachine("x", "fixture"); results <- result{value, err} }()
	}
	seen := map[string]bool{}
	for range cap(results) {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		value, err := openMachine("x", r.value)
		if err != nil || value != "fixture" || seen[r.value] {
			t.Fatal("concurrent writers must share a key and generate distinct ciphertext")
		}
		seen[r.value] = true
	}
}
