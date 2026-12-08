package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/yoke/pkg/fleet"
)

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
