package profilepage

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

func TestProfilePageConform(t *testing.T) {
	revision := strings.Repeat("a", 40)
	layout := []byte("headings:\n  contact: Regional contacts\n")
	selected := card.Card{
		DisplayName: "Regional tools & supplies",
		Emails:      []string{"region@example.invalid"},
		Phones:      []string{"+1-555-0100"},
		Links:       []string{"https://example.invalid/regional?q=a&k=b"},
		Embed:       "https://example.invalid/catalog",
		Agents: []card.AgentEntry{{Name: "agent:regional", SphereChat: true,
			A2ACardURL: "https://example.invalid/a2a", MCPEndpoint: "https://example.invalid/mcp"}},
	}
	document, err := Render(layout, selected, revision)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Regional tools &amp; supplies", "region@example.invalid", "tel:&#43;1-555-0100",
		"regional?q=a&amp;k=b", selected.Embed, "agent:regional", "Sphere chat: open",
		selected.Agents[0].A2ACardURL, selected.Agents[0].MCPEndpoint, "Regional contacts",
		"revision " + revision, "/brand/dhnt-mark.svg", ">niwota</a>"} {
		if !bytes.Contains(document, []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	for _, invalid := range []struct{ name, old, replacement string }{
		{"script", "</head>", "<script></script></head>"},
		{"event", "<body>", "<body onclick='alert(1)'>"},
		{"JS URL", "href=\"/\"", "href=\"javas&#99;ript:alert(1)\""},
		{"external image", "/brand/dhnt-mark.svg\" width", "https://example.invalid/external.svg\" width"},
		{"external style", "</style>", "p{background:url(https://example.invalid/a)}</style>"},
		{"second document", "</html>", "</html><html></html>"},
		{"malformed UTF-8", "<body>", "<body>\xff"},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			mutant := bytes.Replace(document, []byte(invalid.old), []byte(invalid.replacement), 1)
			if bytes.Equal(mutant, document) || CheckStatic(mutant) == nil {
				t.Fatal("static verifier accepted the fixture")
			}
		})
	}
	for _, data := range [][]byte{
		bytes.Repeat([]byte(" "), MaxMarkup+1),
		[]byte("spacing: \xff"),
		[]byte("order: [links]"),
		[]byte("css: 'color: #fff'"),
		[]byte("headings: {contact: ''}"),
		[]byte("headings: {contact: '<script>'}"),
		[]byte("headings: {contact: 'javascript:alert(1)'}"),
	} {
		if _, err := Render(data, selected, revision); err == nil {
			t.Fatal("conform accepted an invalid layout")
		}
	}
	selected.Embed = "javascript:alert(1)"
	if _, err := Render(layout, selected, revision); err == nil {
		t.Fatal("conform accepted invalid card data")
	}
}

func TestProfilePageMarkupCapExcludesCardValues(t *testing.T) {
	const prefix = "https://example.invalid/"
	link := prefix + strings.Repeat("x", card.MaxURLLen-len(prefix))
	selected := card.Card{}
	for range card.MaxAgents {
		selected.Agents = append(selected.Agents, card.AgentEntry{Name: "@steward", A2ACardURL: link, MCPEndpoint: link})
	}
	document, err := Render([]byte("{}"), selected, strings.Repeat("a", 40))
	if err != nil || len(document) <= MaxMarkup {
		t.Fatalf("maximal card render length %d, error %v", len(document), err)
	}
}

func TestProfileReadGrantIsBoundExpiresAndRedeemsOnce(t *testing.T) {
	var access Reads
	now := time.Now()
	ref, err := card.NewArtifactRef("host", "app", strings.Repeat("a", 40), Digest([]byte("bytes")))
	if err != nil {
		t.Fatal(err)
	}
	selection := Selection{"profile", "region", ref, strings.Repeat("b", 32)}
	grant, err := access.Issue(now, "service@example.invalid", selection)
	if err != nil {
		t.Fatal(err)
	}
	redeem := func(at time.Time, principal, request, circle string) bool {
		ref, ok := access.Redeem(at, principal, request, grant, "profile", circle, "app")
		return ok && ref == selection.Reference
	}
	if redeem(now, "viewer@example.invalid", selection.Request, "region") ||
		redeem(now, "service@example.invalid", "other request", "region") ||
		redeem(now, "service@example.invalid", selection.Request, "private") {
		t.Fatal("accepted an unbound or different serving request")
	}
	if !redeem(now, "service@example.invalid", selection.Request, "region") ||
		redeem(now, "service@example.invalid", selection.Request, "region") {
		t.Fatal("grant did not redeem exactly once")
	}
	grant, err = access.Issue(now, "service@example.invalid", selection)
	if err != nil || redeem(now.Add(readTTL), "service@example.invalid", selection.Request, "region") {
		t.Fatal("grant remained usable after expiration")
	}
}
