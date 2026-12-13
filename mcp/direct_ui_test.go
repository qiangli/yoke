package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestRegisteredDefaultCommandUI(t *testing.T) {
	t.Cleanup(func() {
		SetDefaultCommandUI(nil)
		SetCommandResultMeta(nil)
	})
	const stdout = " { \"count\": 42 }\n"
	commands := []RegisteredCommand{
		{Name: "plain", Static: true, Effects: []string{"pure"}},
		{Name: "other", Effects: []string{"pure"}},
		{Name: "own", Static: true, Effects: []string{"pure"}, UI: &CommandUI{HTML: "<main>Own</main>"}},
	}
	for i := range commands {
		commands[i].Run = func(_ context.Context, argv []string, _, _ string) (string, string, int) {
			if len(argv) > 0 && argv[0] == "fail" {
				return stdout, "failed\n", 1
			}
			return stdout, "", 0
		}
	}
	opts := Options{Policy: &Policy{Audit: func(Record) {}}, Registered: func() []RegisteredCommand { return commands }}
	srv := NewServerWithOptions("test", "test", opts)
	cs, ctx := policyClient(t, srv)
	call := func(name string, args ...string) *mcpsdk.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: name, Arguments: map[string]any{"args": args}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	wire := func(value any) string {
		t.Helper()
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	refresh := func() {
		t.Helper()
		if err := NotifyToolsChanged(srv, opts); err != nil {
			t.Fatal(err)
		}
	}
	list := func() map[string]*mcpsdk.Tool {
		t.Helper()
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]*mcpsdk.Tool{}
		for _, tool := range res.Tools {
			result[tool.Name] = tool
		}
		return result
	}
	resources := func(want int, html string) {
		t.Helper()
		res, err := cs.ListResources(ctx, nil)
		if err != nil || len(res.Resources) != want {
			t.Fatalf("resources = %+v, %v; want %d", res, err, want)
		}
		if html != "" {
			res, err := cs.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "ui://bashy/view"})
			if err != nil || len(res.Contents) != 1 || res.Contents[0].Text != html || res.Contents[0].MIMEType != commandUIMIME {
				t.Fatalf("default resource = %+v, %v", res, err)
			}
		}
	}
	baseline := call("plain", "--json")
	failed := call("plain", "fail")
	own := wire(call("own", "--json"))
	before := list()
	view := CommandUI{HTML: "<main>Default</main>"}
	SetDefaultCommandUI(&view)
	view.HTML = "changed by caller"
	refresh()
	after := list()
	if len(after) != len(before) || wire(after["own"]) != wire(before["own"]) {
		t.Fatal("default view changed tool count or own-UI descriptor")
	}
	for _, name := range []string{"plain", "other"} {
		if got := wire(after[name].Meta["ui"]); got != `{"resourceUri":"ui://bashy/view","visibility":["model","app"]}` {
			t.Fatalf("%s UI = %s", name, got)
		}
	}
	resources(2, "<main>Default</main>")
	refresh() // Static commands and a second refresh still share one resource.
	resources(2, "<main>Default</main>")
	if got := wire(call("plain", "--json")); got != wire(baseline) {
		t.Fatalf("default view changed output: %s", got)
	}
	calls := 0
	SetCommandResultMeta(func(name string, argv []string, output string) map[string]any {
		calls++
		if name != "plain" || !reflect.DeepEqual(argv, []string{"--json"}) || output != stdout {
			t.Errorf("hook input = %s, %v, %q", name, argv, output)
		}
		return map[string]any{"dhnt.view/v1": map[string]any{"title": "Count"}, "extra": true}
	})
	res := call("plain", "--json")
	if wire(res.Meta["dhnt.view/v1"]) != `{"title":"Count"}` || res.Meta["extra"] != true {
		t.Fatalf("result metadata = %s", wire(res.Meta))
	}
	delete(res.Meta, "dhnt.view/v1")
	delete(res.Meta, "extra")
	if wire(res) != wire(baseline) {
		t.Fatalf("hook changed content: %s, want %s", wire(res), wire(baseline))
	}
	if got := wire(call("plain", "fail")); got != wire(failed) {
		t.Fatalf("failure changed: %s", got)
	}
	if got := wire(call("own", "--json")); got != own || calls != 1 {
		t.Fatalf("own UI changed or hook called on failure/own UI: %s, calls=%d", got, calls)
	}
	for _, hook := range []func(string, []string, string) map[string]any{
		nil,
		func(string, []string, string) map[string]any { return nil },
		func(string, []string, string) map[string]any { return map[string]any{} },
		func(string, []string, string) map[string]any { panic("view failed") },
	} {
		SetCommandResultMeta(hook)
		if got := wire(call("plain", "--json")); got != wire(baseline) {
			t.Fatalf("empty or panicking hook changed result: %s", got)
		}
	}
	SetDefaultCommandUI(&CommandUI{HTML: "<main>Updated</main>"})
	refresh()
	resources(2, "<main>Updated</main>")
	SetCommandResultMeta(func(string, []string, string) map[string]any {
		t.Error("hook called without default view")
		return nil
	})
	SetDefaultCommandUI(nil)
	refresh()
	resources(1, "")
	if _, err := cs.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: "ui://bashy/view"}); err == nil {
		t.Fatal("unset default resource still readable")
	}
	if wire(list()) != wire(before) || wire(call("plain", "--json")) != wire(baseline) {
		t.Fatal("unsetting default did not restore descriptors and output")
	}
	commands[2].Name = "view"
	SetDefaultCommandUI(&CommandUI{HTML: "<main>Default</main>"})
	if err := NotifyToolsChanged(srv, opts); err == nil {
		t.Fatal("conflicting own view and default resource accepted")
	}
	if wire(list()) != wire(before) {
		t.Fatal("invalid refresh changed tools")
	}
	resources(1, "")
}

func TestRegisteredDefaultCommandUITimeout(t *testing.T) {
	t.Cleanup(func() {
		SetDefaultCommandUI(nil)
		SetCommandResultMeta(nil)
	})
	SetDefaultCommandUI(&CommandUI{HTML: "<main>Default</main>"})
	SetCommandResultMeta(func(string, []string, string) map[string]any {
		return map[string]any{"view": true}
	})
	opts := Options{Policy: &Policy{Audit: func(Record) {}, DefaultTimeout: time.Second}, Registered: func() []RegisteredCommand {
		return []RegisteredCommand{{Name: "timed", Effects: []string{"pure"},
			Run: func(ctx context.Context, argv []string, _, _ string) (string, string, int) {
				if len(argv) > 0 {
					<-ctx.Done()
				}
				return "{}", "", 0
			}}}
	}}
	cs, ctx := policyClient(t, NewServerWithOptions("test", "test", opts))
	for _, wait := range []bool{false, true} {
		args := []string{}
		timeoutMs := 1000
		if wait {
			args = append(args, "wait")
			timeoutMs = 10
		}
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "timed", Arguments: map[string]any{"args": args, "timeout_ms": timeoutMs}})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError != wait || (res.Meta["view"] == true) == wait {
			t.Fatalf("wait=%v result=%+v", wait, res)
		}
	}
}

func TestRegisteredCommandUI(t *testing.T) {
	const html = "<main>View</main>"
	const uri = "ui://bashy/registered-view"
	const mime = "text/html;profile=mcp-app"
	catalog := fleet.New(fleet.WithRoot(t.TempDir()))
	record := fleet.Command{Name: "registered-view", Script: "true", Effects: []string{"pure"}, UI: "view.html"}
	if err := catalog.SaveCommand(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalog.CommandDirs()[0], record.UI), []byte(html), 0600); err != nil {
		t.Fatal(err)
	}
	record, ok := catalog.Command(record.Name)
	if !ok || record.UI != "view.html" {
		t.Fatalf("command UI did not round trip: %+v", record)
	}
	view, err := record.ReadUI()
	if err != nil {
		t.Fatal(err)
	}
	command := RegisteredCommand{Name: record.Name, Effects: record.Effects, Static: true,
		Run: func(_ context.Context, _ []string, stdin, _ string) (string, string, int) {
			return stdin, "", 0
		}}
	opts := Options{Policy: &Policy{Audit: func(Record) {}}, Registered: func() []RegisteredCommand { return []RegisteredCommand{command} }}
	plain := NewServerWithOptions("test", "test", opts)
	plainClient, plainCtx := policyClient(t, plain)
	call := func(cs *mcpsdk.ClientSession, ctx context.Context, stdout string) *mcpsdk.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: record.Name, Arguments: map[string]any{"stdin": stdout}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	wire := func(value any) string {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	const stdout = " { \"count\": 42 }\n"
	plainResult := call(plainClient, plainCtx, stdout)
	legacy := wire(plainResult)
	envelope := wire(map[string]any{"stdout": stdout, "stderr": "", "exit_code": 0})
	if wire(plainResult.StructuredContent) != envelope || plainResult.Content[0].(*mcpsdk.TextContent).Text != envelope {
		t.Fatalf("legacy result = %s, want envelope %s", legacy, envelope)
	}

	command.UI = &CommandUI{URI: uri, HTML: view}
	srv := NewServerWithOptions("test", "test", opts)
	cs, ctx := policyClient(t, srv)
	list := func() *mcpsdk.Tool {
		t.Helper()
		res, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range res.Tools {
			if tool.Name == record.Name {
				return tool
			}
		}
		t.Fatalf("missing tool %s", record.Name)
		return nil
	}
	if got := wire(list().Meta["ui"]); got != `{"resourceUri":"ui://bashy/registered-view","visibility":["model","app"]}` {
		t.Fatalf("tool UI metadata = %s", got)
	}
	if err := NotifyToolsChanged(srv, opts); err != nil {
		t.Fatal(err)
	}
	resources, err := cs.ListResources(ctx, nil)
	if err != nil || len(resources.Resources) != 1 || resources.Resources[0].URI != uri || resources.Resources[0].MIMEType != mime {
		t.Fatalf("list resources = %+v, %v", resources, err)
	}
	resource, err := cs.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
	if err != nil || len(resource.Contents) != 1 || resource.Contents[0].Text != html || resource.Contents[0].MIMEType != mime {
		t.Fatalf("read resource = %+v, %v", resource, err)
	}
	res := call(cs, ctx, stdout)
	if wire(res.StructuredContent) != `{"count":42}` || res.Content[0].(*mcpsdk.TextContent).Text != stdout {
		t.Fatalf("UI result = %s", wire(res))
	}
	for _, output := range []string{"null", "[]", "{} {}", "{", "log\n{}"} {
		fallback := call(cs, ctx, output)
		// A view command's text is what the CLI printed; the envelope stays structured.
		if got := wire(fallback.StructuredContent); got != wire(map[string]any{"stdout": output, "stderr": "", "exit_code": 0}) || fallback.Content[0].(*mcpsdk.TextContent).Text != output {
			t.Errorf("result for %q = %s with text %q, want the envelope and text %q", output, got, fallback.Content[0].(*mcpsdk.TextContent).Text, output)
		}
	}

	command.UI = nil
	if err := NotifyToolsChanged(srv, opts); err != nil {
		t.Fatal(err)
	}
	if _, ok := list().Meta["ui"]; ok {
		t.Fatal("tool retains UI metadata after refresh")
	}
	resources, err = cs.ListResources(ctx, nil)
	if err != nil || len(resources.Resources) != 0 {
		t.Fatalf("resources after refresh = %+v, %v", resources, err)
	}
	if got := wire(call(cs, ctx, stdout)); got != legacy {
		t.Fatalf("result after refresh = %s, want %s", got, legacy)
	}
}
