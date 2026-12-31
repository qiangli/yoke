package kb

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/yoke/mcp"
)

func TestMCPSearchRealCall(t *testing.T) {
	_, kbDir := isolateKBEnv(t)
	emb := &fakePageEmbedder{
		dim: 4,
		table: map[string][]float32{
			"gpu-hang":         {1, 0, 0, 0},
			"video card stuck": {0.99, 0.1, 0, 0},
			"unrelated":        {0, 0, 0, 1},
		},
		fallback: []float32{0, 0, 0, 1},
	}
	origEmb := testPageEmbedder
	testPageEmbedder = emb
	t.Cleanup(func() { testPageEmbedder = origEmb })

	s := Open(kbDir)
	if err := s.Write(&Page{
		Slug: "gpu-hang", Type: TypeGotcha,
		Title: "ROCm gpu-hang at high res", Description: "gpu-hang fix",
		Body: "Reduce resolution to avoid gpu-hang.",
	}, "add"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runKBWithErr(t, kbDir, "prepare", "--json"); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	ctx := context.Background()
	srv, err := mcp.BuildServer("test-kb", "0", mcp.Options{
		Registered: func() []mcp.RegisteredCommand { return []mcp.RegisteredCommand{MCPSearchCommand()} },
	})
	if err != nil {
		t.Fatalf("BuildServer: %v", err)
	}
	st, ct := mcpsdk.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "kb-test-client", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// Verify kb_search is listed with the mode parameter enum.
	listed, err := cs.ListTools(ctx, &mcpsdk.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var def *mcpsdk.Tool
	for _, tool := range listed.Tools {
		if tool.Name == "kb_search" {
			def = tool
			break
		}
	}
	if def == nil {
		t.Fatalf("kb_search tool not listed")
	}
	rawSchema, _ := json.Marshal(def.InputSchema)
	for _, want := range []string{`"mode"`, `"auto"`, `"lexical"`, `"semantic"`, `"hybrid"`} {
		if !strings.Contains(string(rawSchema), want) {
			t.Fatalf("kb_search schema missing %s: %s", want, rawSchema)
		}
	}

	// Real MCP CallTool: hybrid paraphrase match.
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "kb_search",
		Arguments: map[string]any{
			"query": "video card stuck",
			"mode":  "hybrid",
			"dir":   kbDir,
		},
	})
	if err != nil {
		t.Fatalf("CallTool hybrid: %v", err)
	}
	if res.IsError {
		t.Fatalf("CallTool hybrid returned error: %+v", res)
	}
	var runOut mcp.RunToolOutput
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &runOut); err != nil {
		t.Fatalf("unmarshal StructuredContent: %v (%s)", err, b)
	}
	if runOut.ExitCode != 0 {
		t.Fatalf("MCP kb_search exit=%d stderr=%s", runOut.ExitCode, runOut.Stderr)
	}

	var mcpPayload struct {
		Mode  string          `json:"mode"`
		Pages []searchHitJSON `json:"pages"`
	}
	if err := json.Unmarshal([]byte(runOut.Stdout), &mcpPayload); err != nil {
		t.Fatalf("unmarshal kb_search stdout: %v\n%s", err, runOut.Stdout)
	}
	if mcpPayload.Mode != ModeHybrid || len(mcpPayload.Pages) != 1 || mcpPayload.Pages[0].Slug != "gpu-hang" {
		t.Fatalf("unexpected MCP hybrid result: %+v", mcpPayload)
	}

	// Compare exact parity with CLI `kb search --json`.
	cliOut, _, err := runKBWithErr(t, kbDir, "search", "video card stuck", "--mode", "hybrid", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(runOut.Stdout) != strings.TrimSpace(cliOut) {
		t.Fatalf("MCP and CLI JSON differ:\nMCP:\n%s\nCLI:\n%s", runOut.Stdout, cliOut)
	}

	// Real MCP CallTool: lexical mode misses paraphrase (proves mode parameter works).
	resLex, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "kb_search",
		Arguments: map[string]any{
			"query": "video card stuck",
			"mode":  "lexical",
			"dir":   kbDir,
		},
	})
	if err != nil {
		t.Fatalf("CallTool lexical: %v", err)
	}
	var lexOut mcp.RunToolOutput
	b2, _ := json.Marshal(resLex.StructuredContent)
	_ = json.Unmarshal(b2, &lexOut)
	var lexPayload struct {
		Mode  string          `json:"mode"`
		Pages []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(lexOut.Stdout), &lexPayload)
	if lexPayload.Mode != ModeLexical || len(lexPayload.Pages) != 0 {
		t.Fatalf("unexpected MCP lexical result: %+v", lexPayload)
	}

	// Real MCP CallTool: auto fallback when no model exists.
	testPageEmbedder = nil
	resAuto, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "kb_search",
		Arguments: map[string]any{
			"query": "gpu-hang",
			"mode":  "auto",
			"dir":   kbDir,
		},
	})
	if err != nil {
		t.Fatalf("CallTool auto fallback: %v", err)
	}
	var autoOut mcp.RunToolOutput
	b3, _ := json.Marshal(resAuto.StructuredContent)
	_ = json.Unmarshal(b3, &autoOut)
	var autoPayload struct {
		Mode     string          `json:"mode"`
		Fallback bool            `json:"fallback"`
		Notice   string          `json:"notice"`
		Pages    []searchHitJSON `json:"pages"`
	}
	_ = json.Unmarshal([]byte(autoOut.Stdout), &autoPayload)
	if autoPayload.Mode != ModeLexical || !autoPayload.Fallback || !strings.Contains(autoPayload.Notice, "bashy kb prepare") {
		t.Fatalf("unexpected MCP auto fallback: %+v", autoPayload)
	}
	if !slices.ContainsFunc(autoPayload.Pages, func(h searchHitJSON) bool { return h.Slug == "gpu-hang" }) {
		t.Fatalf("expected gpu-hang in fallback hits, got %+v", autoPayload.Pages)
	}
}
