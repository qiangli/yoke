package profilepage

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"html/template"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/social/card"
	"gopkg.in/yaml.v3"
)

const LayoutFile = "layout.yaml"

var revisionPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

// The layout is the editable surface. Chrome, palette, landmark order, link
// semantics and card rendering are fixed by the trusted renderer.
type layout struct {
	Order    []string          `yaml:"order"`
	Headings map[string]string `yaml:"headings"`
	Spacing  string            `yaml:"spacing"`
	Emphasis string            `yaml:"emphasis"`
}

var defaultOrder = []string{"contact", "links", "embed"}
var defaultHeadings = map[string]string{"contact": "Contact", "links": "Links", "embed": "Embed"}

func parseLayout(data []byte) (layout, error) {
	var l layout
	if len(data) > MaxMarkup || !utf8.Valid(data) {
		return l, errors.New("profile page: invalid layout size or encoding")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&l); err != nil || decoder.Decode(new(any)) != io.EOF {
		return l, errors.New("profile page: expected one layout with supported fields")
	}
	if l.Order == nil {
		l.Order = defaultOrder
	}
	seen := make(map[string]bool)
	for _, section := range l.Order {
		if _, ok := defaultHeadings[section]; !ok || seen[section] {
			return l, errors.New("profile page: invalid or repeated section")
		}
		seen[section] = true
	}
	if len(seen) != len(defaultHeadings) {
		return l, errors.New("profile page: every section must be included in the layout")
	}
	for key, heading := range l.Headings {
		if !seen[key] || !safeHeading(heading) {
			return l, errors.New("profile page: invalid section heading")
		}
	}
	switch l.Spacing {
	case "", "compact", "comfortable":
	default:
		return l, errors.New("profile page: invalid spacing")
	}
	if l.Emphasis != "" && !seen[l.Emphasis] {
		return l, errors.New("profile page: invalid emphasis section")
	}
	return l, nil
}

func safeHeading(text string) bool {
	if text == "" || len(text) > 120 || strings.TrimSpace(text) != text {
		return false
	}
	for _, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune(" -&’'", r) {
			return false
		}
	}
	return true
}

type pageLink struct {
	Label  string
	Href   template.URL
	Scheme string
	Linked bool
}
type pageAgent struct {
	Name       string
	SphereChat bool
	A2A, MCP   *pageLink
}
type pageSection struct {
	ID, Heading string
	Emphasized  bool
	Links       []pageLink
}
type page struct {
	Title, Revision, Spacing string
	Sections                 []pageSection
	Agents                   []pageAgent
}

var document = template.Must(template.New("niwota").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · niwota</title>
<link rel="icon" type="image/svg+xml" href="/brand/dhnt-mark.svg" media="(prefers-color-scheme: light)">
<link rel="icon" type="image/svg+xml" href="/brand/dhnt-mark-dark.svg" media="(prefers-color-scheme: dark)">
<link rel="icon" type="image/png" sizes="32x32" href="/brand/dhnt-mark-32.png">
<link rel="apple-touch-icon" sizes="180x180" href="/brand/dhnt-mark-180.png">
<style>
:root{color-scheme:light dark;--accent:#004f61;--ink:#14191b;--paper:#fff;--muted:#4a5256;--line:#b6c3c8;--card:#eef5f7;--radius:.5rem;--space-1:.25rem;--space-2:.5rem;--space-3:1rem;--space-4:2rem}
@media (prefers-color-scheme:dark){:root{--accent:#8fe7f1;--ink:#f1f7fa;--paper:#11191d;--muted:#b9c8ce;--line:#52636d;--card:#1c282e}}
*{box-sizing:border-box}body{margin:0;background:var(--paper);color:var(--ink);font:1rem/1.6 system-ui,sans-serif;overflow-wrap:anywhere}
header{border-block-end:.2rem solid var(--accent);background:var(--card)}header a,.wrap{display:block;max-inline-size:44rem;margin-inline:auto;padding:var(--space-3)}
header img{vertical-align:middle;margin-inline-end:var(--space-2)}a{color:var(--accent);text-decoration:underline;text-underline-offset:.15em}
a:focus-visible{outline:.15rem solid var(--accent);outline-offset:.15rem}h1{font-size:1.75rem}h2{font-size:1.25rem}h3{font-size:1rem}small,footer,#agent_note{font-size:.875rem;color:var(--muted)}
section{margin-block-end:var(--space-4)}.compact section{margin-block-end:var(--space-3)}
.emphasis{padding:var(--space-3);background:var(--card);border-radius:var(--radius)}footer{border-block-start:1px solid var(--line)}
#agent_note{position:absolute;clip-path:inset(50%);inline-size:1px;block-size:1px;overflow:hidden}
</style>
</head>
<body>
<p id="agent_note">For agents, see the profile’s contact routes below.</p>
<header><a href="/"><img src="/brand/dhnt-mark.svg" width="24" height="24" alt="">niwota</a></header>
<main class="wrap {{.Spacing}}">
<h1>{{.Title}}</h1>
{{range .Sections}}<section id="{{.ID}}"{{if .Emphasized}} class="emphasis"{{end}}>
<h2>{{.Heading}}</h2>
<ul>{{range .Links}}<li>{{if .Linked}}<a href="{{.Href}}">{{.Label}}</a>{{else}}{{.Label}}{{end}}</li>{{end}}</ul>
</section>{{end}}
<section id="agents"><h2>For agents</h2>
{{if .Agents}}<ul>{{range .Agents}}<li><h3>{{.Name}}</h3><p>Sphere chat: {{if .SphereChat}}open{{else}}closed{{end}}</p>
{{with .A2A}}<p>A2A card: {{if .Linked}}<a href="{{.Href}}">{{.Label}}</a>{{else}}{{.Label}}{{end}}</p>{{end}}
{{with .MCP}}<p>MCP endpoint: {{if .Linked}}<a href="{{.Href}}">{{.Label}}</a>{{else}}{{.Label}}{{end}}</p>{{end}}
</li>{{end}}</ul>{{else}}<p>No agent routes are published.</p>{{end}}
</section>
</main>
<footer class="wrap">niwota · revision {{.Revision}} · <a href="#agents">For agents</a></footer>
</body>
</html>
`))

// Render compiles a verified layout and one selected card into exact bytes.
// Revision is the immutable source commit, used in the frozen footer.
func Render(data []byte, selected card.Card, revision string) ([]byte, error) {
	body, _, err := render(data, selected, revision, false, nil)
	return body, err
}

var defaultRevision = strings.Repeat("0", 40)

// RenderDefault keeps every field visible, displaying unsafe links as text.
func RenderDefault(selected card.Card) []byte {
	body, _, _ := render([]byte("{}"), selected, defaultRevision, true, nil)
	return body
}

// RenderTeamDefault renders the default card with the viewer-visible roster.
func RenderTeamDefault(selected card.Card, members []string) []byte {
	body, _, _ := render([]byte("{}"), selected, defaultRevision, true, members)
	return body
}

// BufferLimit includes the card values as rendered in the fixed document.
func BufferLimit(selected card.Card) int {
	_, fields, _ := render([]byte("{}"), selected, defaultRevision, true, nil)
	return MaxMarkup + fields
}

func render(data []byte, selected card.Card, revision string, defaults bool, members []string) ([]byte, int, error) {
	if !revisionPattern.MatchString(revision) {
		return nil, 0, errors.New("profile page: invalid revision")
	}
	if err := card.ValidateCard(selected); err != nil {
		return nil, 0, errors.New("profile page: invalid selected card")
	}
	l, err := parseLayout(data)
	if err != nil {
		return nil, 0, err
	}
	p := page{Title: selected.DisplayName, Revision: revision, Spacing: l.Spacing}
	if p.Title == "" {
		p.Title = "Profile"
	}
	if !defaults && !visibleValue(p.Title) {
		return nil, 0, errors.New("profile page: invalid display name")
	}
	sections := make(map[string][]pageLink)
	for _, group := range []struct {
		values      []string
		key, scheme string
	}{{selected.Emails, "contact", "mailto:"}, {selected.Phones, "contact", "tel:"},
		{selected.Links, "links", ""}, {[]string{selected.Embed}, "embed", ""}} {
		for _, value := range group.values {
			if value == "" {
				continue
			}
			entry, err := makeLink(group.scheme, value, defaults)
			if err != nil {
				return nil, 0, err
			}
			sections[group.key] = append(sections[group.key], *entry)
		}
	}
	for _, key := range l.Order {
		if len(sections[key]) == 0 {
			continue
		}
		heading := l.Headings[key]
		if heading == "" {
			heading = defaultHeadings[key]
		}
		p.Sections = append(p.Sections, pageSection{key, heading, l.Emphasis == key, sections[key]})
	}
	if len(members) != 0 {
		roster := pageSection{ID: "members", Heading: "Members"}
		for _, member := range members {
			roster.Links = append(roster.Links, pageLink{Label: member})
		}
		p.Sections = append(p.Sections, roster)
	}
	for _, a := range selected.Agents {
		if !defaults && !visibleValue(a.Name) {
			return nil, 0, errors.New("profile page: invalid agent role")
		}
		a2a, err := makeLink("", a.A2ACardURL, defaults)
		if err != nil {
			return nil, 0, err
		}
		mcp, err := makeLink("", a.MCPEndpoint, defaults)
		if err != nil {
			return nil, 0, err
		}
		p.Agents = append(p.Agents, pageAgent{a.Name, a.SphereChat, a2a, mcp})
	}
	var body bytes.Buffer
	if err := document.Execute(&body, p); err != nil {
		return nil, 0, err
	}
	if err := CheckStatic(body.Bytes()); err != nil && !defaults {
		return nil, 0, err
	}
	if members != nil {
		return body.Bytes(), 0, nil
	}
	// Measure markup with the same structure and the original card fields
	// blanked. This excludes each escaped occurrence and its link destination.
	if selected.DisplayName != "" {
		p.Title = ""
	}
	for _, section := range p.Sections {
		for i := range section.Links {
			link := &section.Links[i]
			link.Label, link.Href = "", template.URL(link.Scheme)
		}
	}
	for i := range p.Agents {
		p.Agents[i].Name = ""
		if p.Agents[i].A2A != nil {
			p.Agents[i].A2A.Label, p.Agents[i].A2A.Href = "", ""
		}
		if p.Agents[i].MCP != nil {
			p.Agents[i].MCP.Label, p.Agents[i].MCP.Href = "", ""
		}
	}
	var markup bytes.Buffer
	if err := document.Execute(&markup, p); err != nil {
		return nil, 0, err
	}
	if markup.Len() > MaxMarkup {
		return nil, 0, errors.New("profile page: markup exceeds 64 KiB")
	}
	return body.Bytes(), body.Len() - markup.Len(), nil
}

func visibleValue(value string) bool {
	return utf8.ValidString(value) && strings.TrimSpace(value) != "" &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

func makeLink(scheme, value string, defaults bool) (*pageLink, error) {
	if value == "" {
		return nil, nil
	}
	href := scheme + value
	if !visibleValue(value) || (scheme == "" && !SafeWebURL(value)) || !safeNavigation(href) {
		if defaults {
			return &pageLink{Label: value}, nil
		}
		return nil, errors.New("profile page: selected card includes an invalid link")
	}
	// Only the validated navigation schemes above reach html/template.
	return &pageLink{Label: value, Href: template.URL(href), Scheme: scheme, Linked: true}, nil
}

func Digest(document []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(document))
}
