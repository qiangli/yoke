package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A typed tool the host registers reaches the Execute hook and its handler
// with its declared effects audited; the effect grants do not gate it,
// because the host answers GatedResult itself after its tier check. A tool
// that is not declared keeps the unknown-command denial.
func TestPolicyTypedToolReachesHost(t *testing.T) {
	var records []Record
	executed := 0
	policy := &Policy{
		Audit: func(r Record) { records = append(records, r) },
		Typed: map[string][]string{"shape_approve": {"read", "destroy"}},
		Execute: func(ctx context.Context, call *mcpsdk.CallToolRequest, next func(context.Context) (mcpsdk.Result, error)) (mcpsdk.Result, error) {
			executed++
			return GatedResult([]string{"destroy"}), nil
		},
	}
	srv, err := BuildServer("test", "1", Options{Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	type in struct {
		App string `json:"app"`
	}
	handled := 0
	handler := func(context.Context, *mcpsdk.CallToolRequest, in) (*mcpsdk.CallToolResult, any, error) {
		handled++
		return nil, nil, nil
	}
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "shape_approve"}, handler)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "shape_other"}, handler)
	ctx := context.Background()
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "shape_approve", Arguments: map[string]any{"app": "notes"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || executed != 1 || handled != 0 {
		t.Fatalf("typed call: isError=%v executed=%d handled=%d", res.IsError, executed, handled)
	}
	if len(records) != 1 || !records[0].Allowed || len(records[0].Effects) != 2 || records[0].Effects[1] != "destroy" {
		t.Fatalf("audit = %+v", records)
	}
	res, err = cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "shape_other", Arguments: map[string]any{"app": "notes"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || executed != 1 || handled != 0 || len(records) != 2 || records[1].Allowed {
		t.Fatalf("undeclared call: isError=%v executed=%d handled=%d audit=%+v", res.IsError, executed, handled, records)
	}
}
