package kb

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Page is one kb entry: an OKF-style concept page — YAML frontmatter over a
// distilled markdown body. The body is strategy, not transcript: a few
// sentences plus the concrete evidence, with failure entries phrased as
// guardrails. Markdown links between pages are the only graph.
type Page struct {
	Slug string `yaml:"-"` // filename stem under pages/

	// Default marks a read-only page from the default store (defaults.go):
	// never written back, never persisted.
	Default bool `yaml:"-" json:"default,omitempty"`

	// ID and Seq are the page's other two handles beside the slug (ref.Shape):
	// ID is a UUIDv7 — the identity, universal across hosts and rings — and Seq
	// the running number unique within THIS ring, the one a human types
	// (`kb:22`). Both are minted by Store.Write when empty, never on read; a
	// page that predates them resolves by slug until it is next written.
	ID  string `yaml:"id,omitempty"`
	Seq int    `yaml:"seq,omitempty"`

	// RuleKey identifies the exact question and options answered by a rule page.
	RuleKey string `yaml:"rule_key,omitempty" json:"rule_key,omitempty"`
	// RuleVerdict preserves the approval verdict when a named choice differs from it.
	RuleVerdict string `yaml:"rule_verdict,omitempty" json:"rule_verdict,omitempty"`
	// RuleContext binds learned approvals to the source, owner, kind and app.
	RuleContext string `yaml:"rule_context,omitempty" json:"rule_context,omitempty"`

	Form        string   `yaml:"form,omitempty"` // note|page (the SHAPE; a legacy record with none reads as page)
	Type        string   `yaml:"type"`           // lesson|gotcha|runbook|decision|fact (OKF: the one required field)
	Title       string   `yaml:"title"`
	Description string   `yaml:"description"` // "what + WHEN this applies" — the routing surface
	Tags        []string `yaml:"tags,omitempty"`
	Scope       *Scope   `yaml:"scope,omitempty"`
	Status      string   `yaml:"status,omitempty"` // candidate|validated|stale|superseded
	Evidence    string   `yaml:"evidence,omitempty"`
	Source      *Source  `yaml:"source,omitempty"`
	Created     string   `yaml:"created,omitempty"` // RFC 3339
	Updated     string   `yaml:"updated,omitempty"`
	// Timestamp and Resource are the OKF v0.1 conventional fields (design
	// §6.4): timestamp = updated (else created), resource = the ref or URL of
	// the thing the page describes. The OKF render (okf.go) fills them; a
	// store write never does, so on-disk pages are unchanged.
	Timestamp    string `yaml:"timestamp,omitempty"`
	Resource     string `yaml:"resource,omitempty"`
	Supersedes   string `yaml:"supersedes,omitempty"`
	SupersededBy string `yaml:"superseded_by,omitempty"`
	// ValidFrom and ValidTo are the page's validity interval [from, to),
	// RFC 3339, written by `kb supersede` through pkg/kblife (old.valid_to =
	// new.valid_from = the supersede instant). Empty = open bound, so every
	// page written before intervals existed is unchanged on disk.
	ValidFrom string `yaml:"valid_from,omitempty"`
	ValidTo   string `yaml:"valid_to,omitempty"`
	// Export marks an agent-ring note visible to DESCENDANT episodes (design
	// §4): a delegate sees its ancestors' exported notes and nothing else of
	// theirs. Set by `kb note add --export`.
	Export bool `yaml:"export,omitempty"`
	// Proposal is the audit block of a `kb consolidate` candidate: rule,
	// sources and the source state observed (consolidate.go). Absent on every
	// other page.
	Proposal *Proposal `yaml:"proposal,omitempty"`

	// Workflow retains reported provenance; it is never a verification grant.
	Workflow *WorkflowLearning `yaml:"workflow,omitempty"`

	Body string `yaml:"-"`
}

// Scope narrows where a page applies. Empty fields = applies everywhere; a
// page scoped to repos it doesn't match is filtered out of search results.
type Scope struct {
	Repos []string `yaml:"repos,omitempty"` // repo basenames
	OS    string   `yaml:"os,omitempty"`    // GOOS value
}

// Source records provenance: which tool wrote the page, on which host
// (the cloudbox-registered agent name when paired), in which episode.
type Source struct {
	Tool    string `yaml:"tool,omitempty"`
	Host    string `yaml:"host,omitempty"`
	Episode string `yaml:"episode,omitempty"`
	// ParentEpisode is the episode that spawned Episode (design §4 lineage).
	// It is the ancestry edge the agent ring's working-memory gate walks.
	ParentEpisode string `yaml:"parent_episode,omitempty"`
	// Origin is where the TEXT came from (story 6cda7aa26efd): person, agent,
	// tool or outside — person highest, outside lowest, nothing ever raises
	// it. Absent on every page written before the field existed; it reads as
	// unknown and stays that way until a lower write touches it. Whether the
	// person confirmed the text is a second fact, carried by status +
	// evidence (kb.Confirmed), never by this field.
	Origin string `yaml:"origin,omitempty"`
}

// Page types (OKF `type`) and the validation ladder statuses.
const (
	TypeLesson   = "lesson"
	TypeGotcha   = "gotcha"
	TypeRunbook  = "runbook"
	TypeDecision = "decision"
	TypeFact     = "fact"
	// TypeRule marks an approval-rule page created by bashy approve. It is
	// deliberately excluded from ValidType so general knowledge commands do not
	// author rules as ordinary pages.
	TypeRule = "rule"

	StatusCandidate  = "candidate"
	StatusValidated  = "validated"
	StatusStale      = "stale"
	StatusSuperseded = "superseded"
)

// IsApprovalRule reports whether p holds a learned or configured approval rule
// rather than general KB knowledge (type: rule or a non-empty rule_key).
func IsApprovalRule(p *Page) bool {
	if p == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.Type), TypeRule) || strings.TrimSpace(p.RuleKey) != ""
}

// ExcludeApprovalRules returns a new slice containing only non-approval-rule
// pages, preserving order.
func ExcludeApprovalRules(pages []*Page) []*Page {
	if len(pages) == 0 {
		return pages
	}
	out := make([]*Page, 0, len(pages))
	for _, p := range pages {
		if !IsApprovalRule(p) {
			out = append(out, p)
		}
	}
	return out
}

// Record forms — the SHAPE of a record, orthogonal to Type (the WHY). Two are
// stored as a Page on disk: FormNote (description optional, body free — the
// memo/documentation shape) and FormPage (today's concept page). FormRelation
// is a claim stored in graph.jsonl, not a Page; FormCode is a view over the
// code graph, never a stored record. Both are in the reader vocabulary so a
// caller can name them, but neither is ever written here.
const (
	FormNote     = "note"
	FormPage     = "page"
	FormRelation = "relation"
	FormCode     = "code"
)

var pageTypes = []string{TypeLesson, TypeGotcha, TypeRunbook, TypeDecision, TypeFact}

// forms is the full reader vocabulary a --form flag may name.
var forms = []string{FormNote, FormPage, FormRelation, FormCode}

// storableForms are the forms a Page record on disk may actually carry — a
// write to any other form is refused (relation lives in the graph, code is a
// view).
var storableForms = []string{FormNote, FormPage}

// ValidType reports whether t is one of the OKF page types kb writes.
func ValidType(t string) bool { return slices.Contains(pageTypes, t) }

// ValidForm reports whether f is a recognized record form (the reader
// vocabulary: note|page|relation|code).
func ValidForm(f string) bool { return slices.Contains(forms, f) }

// StorableForm reports whether f is a form a Page may be WRITTEN as (note|page).
func StorableForm(f string) bool { return slices.Contains(storableForms, f) }

// EffForm is the page's form with the legacy default applied: a record with no
// form: reads as a page.
func (p *Page) EffForm() string {
	if p.Form == "" {
		return FormPage
	}
	return p.Form
}

// ParsePage reads a page file: a YAML frontmatter block followed by the
// markdown body. Same permissive framing as skills.ParseFrontmatter —
// unknown fields are ignored, kb reads the world's pages, it doesn't lint
// them.
func ParsePage(slug string, b []byte) (*Page, error) {
	s := string(b)
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return nil, fmt.Errorf("kb: %s: no frontmatter block", slug)
	}
	_, rest, _ := strings.Cut(s, "\n")
	fm, body, ok := strings.Cut(rest, "\n---")
	if !ok {
		return nil, fmt.Errorf("kb: %s: unterminated frontmatter block", slug)
	}
	var p Page
	if err := yaml.Unmarshal([]byte(fm), &p); err != nil {
		return nil, fmt.Errorf("kb: %s: frontmatter: %w", slug, err)
	}
	p.Slug = slug
	// Legacy records predate the form facet; they read as pages. The writer
	// always emits form:, so this default only ever fills an older record.
	if p.Form == "" {
		p.Form = FormPage
	}
	// Drop the newline that closed the fence and one blank separator line.
	body = strings.TrimPrefix(body, "\r")
	body = strings.TrimPrefix(body, "\n")
	p.Body = strings.TrimRight(strings.TrimPrefix(body, "\n"), "\n")
	return &p, nil
}

// Marshal renders the page back to its on-disk form.
func (p *Page) Marshal() ([]byte, error) {
	fm, err := yaml.Marshal(p)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.Write(fm)
	b.WriteString("---\n")
	if body := strings.TrimSpace(p.Body); body != "" {
		b.WriteString("\n")
		b.WriteString(body)
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}

// Slugify derives a filename stem from a title: lowercase, runs of
// non-alphanumerics collapsed to single dashes, capped for sane filenames.
func Slugify(title string) string {
	var b strings.Builder
	dash := true // suppress a leading dash
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" {
		return "page"
	}
	return s
}
