package weave

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSprintBudgetReportsCheckedDeliveryCapability(t *testing.T) {
	cmd := newSprintBudgetCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"capabilities", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		CheckedDelivery bool `json:"checked_delivery"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !got.CheckedDelivery {
		t.Fatalf("capabilities: %s (%v)", out.String(), err)
	}
}
