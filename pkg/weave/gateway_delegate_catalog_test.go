package weave

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// fakeWorkerCatalog installs a fake CLI tool whose `login status` check
// passes only when signedIn, and whose launch touches marker.
func fakeWorkerCatalog(t *testing.T, name string, signedIn bool) (*fleet.Catalog, string) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "launched")
	bin := filepath.Join(dir, name)
	check := "echo 'Not logged in'; exit 1"
	if signedIn {
		check = "echo 'Logged in'; exit 0"
	}
	script := "#!/bin/sh\nif [ \"$1 $2\" = \"login status\" ]; then " + check + "; fi\ntouch " + marker + "\necho " + name + "-done\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cat := fleet.New(fleet.WithRoot(t.TempDir()))
	tool := fleet.Tool{Name: name, Kind: "cli", CLI: fleet.ToolCLI{Binary: bin}}
	tool.CLI.Launch.Exec = "{binary} exec {prompt}"
	if name == "zcode" {
		// The bare name zcode is an alias of the agent zcode-glm-5.4, so its
		// launch binds a model, and a tool with no {model} in its template is
		// refused. The real zcode tool carries the model; so does this one.
		tool.CLI.Launch.Exec = "{binary} exec --model {model} {prompt}"
	}
	tool.CLI.Launch.Auth.CheckExec = "login status"
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	prev, prevTimeout := fleetCatalog, gatewayWorkerProbeTimeout
	fleetCatalog = func() *fleet.Catalog { return cat }
	gatewayWorkerProbeTimeout = 5 * time.Second
	t.Cleanup(func() { fleetCatalog, gatewayWorkerProbeTimeout = prev, prevTimeout })
	return cat, marker
}

func delegateDirective(t *testing.T, worker string) gatewayDirective {
	t.Helper()
	var d gatewayDirective
	raw := `{"verb":"delegate","host":"h","task_id":"t","idempotency_key":"k","args":{"worker":"` + worker + `","prompt":"do it"}}`
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// zcode is in the weave roster and the catalog (not the old hard-coded
// list): signed in it launches, signed out ProbeWorker refuses it clearly.
func TestGatewayDelegateZcodeFromCatalog(t *testing.T) {
	_, marker := fakeWorkerCatalog(t, "zcode", true)
	text, exit, _ := executeGatewayDirective(context.Background(), delegateDirective(t, "zcode"), t.TempDir())
	if exit != 0 || !strings.Contains(text, "zcode-done") {
		t.Fatalf("signed-in zcode: text %q exit %d", text, exit)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("signed-in zcode did not launch: %v", err)
	}
}

func TestGatewayDelegateZcodeRefusedWhenNotSignedIn(t *testing.T) {
	_, marker := fakeWorkerCatalog(t, "zcode", false)
	text, exit, verified := executeGatewayDirective(context.Background(), delegateDirective(t, "zcode"), t.TempDir())
	if exit == 0 || !verified || !strings.Contains(text, "worker zcode credential state missing") {
		t.Fatalf("signed-out zcode: text %q exit %d verified %v", text, exit, verified)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("zcode launched despite a failed subscription check")
	}
}

// ycode is a catalog tool that is not a roster member name: catalog
// resolution alone must accept it when signed in.
func TestGatewayDelegateYcodeFromCatalog(t *testing.T) {
	_, marker := fakeWorkerCatalog(t, "ycode", true)
	text, exit, _ := executeGatewayDirective(context.Background(), delegateDirective(t, "ycode"), t.TempDir())
	if exit != 0 || !strings.Contains(text, "ycode-done") {
		t.Fatalf("signed-in ycode: text %q exit %d", text, exit)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("signed-in ycode did not launch: %v", err)
	}
}

func TestGatewayDelegateUnknownWorkerRefused(t *testing.T) {
	fakeWorkerCatalog(t, "zcode", true)
	text, exit, _ := executeGatewayDirective(context.Background(), delegateDirective(t, "nosuchworker"), t.TempDir())
	if exit != 2 || !strings.Contains(text, "worker missing or unsupported") || !strings.Contains(text, "nosuchworker") {
		t.Fatalf("unknown worker: text %q exit %d", text, exit)
	}
}
