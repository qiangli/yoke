package social

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/social/card"
)

func TestRenderHidesUnsafeLinks(t *testing.T) {
	v := View{
		ID: "retail",
		Card: card.Card{
			DisplayName: "Retail",
			Links:       []string{"https://example.com", "javascript:alert(1)"},
		},
	}

	md := RenderMarkdown(v)
	if strings.Contains(md, "javascript:") {
		t.Fatalf("RenderMarkdown leaked unsafe link:\n%s", md)
	}
	if !strings.Contains(md, "https://example.com") || !strings.Contains(md, "unsafe link hidden") {
		t.Fatalf("RenderMarkdown missing safe link or hidden note:\n%s", md)
	}

	vc := RenderVCard(v)
	if strings.Contains(vc, "javascript:") {
		t.Fatalf("RenderVCard leaked unsafe link:\n%s", vc)
	}
	if !strings.Contains(vc, "https://example.com") || !strings.Contains(vc, "unsafe link hidden") {
		t.Fatalf("RenderVCard missing safe link or hidden note:\n%s", vc)
	}
}
