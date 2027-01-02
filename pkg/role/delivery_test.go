package role

import (
	"strings"
	"testing"
)

func TestDeliveryBriefIncludesNamedProjectSearchRule(t *testing.T) {
	const want = "Search only in named project folders, never from your home folder or /."
	if !strings.Contains(DeliveryBrief, want) {
		t.Fatalf("DeliveryBrief missing %q:\n%s", want, DeliveryBrief)
	}
}
