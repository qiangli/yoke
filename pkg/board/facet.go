package board

import (
	"bytes"
	"encoding/json"
	"os"
	"os/user"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/weave"
)

// Facets of the board. "Show private" off is the owner looking at the
// visitor facet of the same record.
//
// The names are the relationship stamps' (pkg/webconsole/app_facet.go, R11
// of docs/plan-shapeware-facets-surfaces-runtime.md). Only owner and visitor
// are told apart here: "member" answers like visitor until members by circle
// are built, and so does every word this package does not know.
//
// ONE function, applyFacet, decides what is left of a board for a facet,
// and it runs on the collected record BEFORE anything is derived
// from it: counts, totals, progress figures, lanes, rows, panels and gauges
// are then figures of the public items alone. A page, the live stream and
// `sprint board --public-only` all read that record; none hides anything
// itself.
//
// It is a view for the owner who shows the page, never an access right: a
// facet here narrows what an owner sees and adds nothing for anybody.
//
// Unknown is private (weave.SprintVisibility). What cannot be tied to a
// public sprint or story is left out whole: pipeline runs, claims, the
// steward's and the sessions' panels, warnings.

// Facet is whose view of the board a record is.
type Facet string

const (
	FacetOwner   Facet = "owner"
	FacetVisitor Facet = "visitor"
)

// ParseFacet reads a facet as a request or an option names it. No word and
// "owner" are the owner's whole board; every other word, known elsewhere
// ("member", "account", "anonymous") or not, is the visitor facet.
func ParseFacet(word string) Facet {
	switch strings.ToLower(strings.TrimSpace(word)) {
	case "", string(FacetOwner):
		return FacetOwner
	}
	return FacetVisitor
}

// publicPanels are the panels built for the public view: those that are
// projections of the board's sprints, stories and runs.
func publicPanels() *Registry {
	return NewRegistry(todoPanel(), sprintPanel(), runPanel(), utilizationPanel(), workPanel())
}

// applyFacet is the filter: board + facet -> board. It changes b in place; b
// must not be finalized. The owner's board is left as it is; every other
// facet gets the visitor's: the sprints and stories marked public.
func applyFacet(b *Board, facet Facet, marks *weave.SprintVisibility) {
	if facet == FacetOwner {
		return
	}
	b.Facet = FacetVisitor
	b.PageCounts = nil // they count every agent and session
	// Attribute runs while every sprint is still here: a run of a private
	// sprint must not pass as a run of none.
	var links []weave.SprintRunLink
	uuid := map[int64]string{}
	public := map[int64]bool{}
	for _, s := range b.Sprints {
		uuid[s.ID] = s.UUID
		public[s.ID] = marks.SprintPublic(s.ID, s.UUID)
		for _, ref := range s.RunRefs {
			links = append(links, weave.SprintRunLink{Sprint: s.ID, Done: s.Column == "done", UpdatedAt: s.UpdatedAt,
				Repo: ref.Repo, ID: ref.ID, Queue: ref.Queue, Born: ref.Born})
		}
	}
	sprints := make([]Sprint, 0, len(b.Sprints))
	for _, s := range b.Sprints {
		if !public[s.ID] {
			continue
		}
		// Title, status and the people stay. Free text the card quotes can
		// name private things; references and checkouts are the owner's. The
		// thread is not part of the record: the route reads its events only.
		s.Epic, s.Continuity, s.ContinuityRef, s.SpecRef, s.MeetRoomRef = "", "", "", "", ""
		s.StoryRoots, s.RunRefs = nil, nil
		sprints = append(sprints, s)
	}
	b.Sprints = sprints

	stories := map[string]bool{}
	todos := make([]Todo, 0, len(b.Todos))
	for _, t := range b.Todos {
		if !public[t.SprintID] || !marks.StoryPublic(t.ID, t.SprintID, uuid[t.SprintID]) {
			continue
		}
		stories[t.ID] = true
		todos = append(todos, t)
	}
	b.Todos = todos

	runs := make([]Run, 0, len(b.Runs))
	for _, r := range b.Runs {
		if r.SprintID == 0 {
			r.SprintID = weave.SprintForRun(links, r.Repo, r.ID, r.Queue, r.Created)
		}
		if !public[r.SprintID] || r.TodoID != "" && !stories[r.TodoID] {
			continue
		}
		runs = append(runs, r)
	}
	b.Runs = runs

	for i := range b.Agents {
		b.Agents[i].Task = ""
		if !public[b.Agents[i].Sprint] {
			b.Agents[i].Sprint = 0
		}
	}
	// The ready list quotes acceptance text and delivery references of done
	// cards: none of it is in the visitor's view (derive adds no panel).
	b.ready = nil
	b.DagRuns, b.Claims, b.Warnings, b.Trip = nil, nil, nil, Trip{}
	b.dashboard = dashboardInputs{}
	b.BashyHidden = false
}

// PublicStory is a story's detail for the public view: its own words stay,
// the titles of what it cites do not (a citation can name a private item).
func PublicStory(st *Story) *Story {
	if st == nil {
		return nil
	}
	pub := *st
	pub.Outbound = nil
	return &pub
}

var (
	homePathRE = regexp.MustCompile(`(?i)(?:~|/Users/[^/\s"'<>]+|/home/[^/\s"'<>]+|/root|[A-Z]:[\\/]+Users[\\/]+[^\\/\s"'<>]+)(?:[\\/][^\s"'<>,;)\]]*)?`)
	emailRE    = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

// Scrubber leaves out of any text what the public view never shows, whatever
// item it stands in: paths under a home folder, this computer's name, account
// names, and the words the owner listed.
type Scrubber struct {
	paths []string
	words []*regexp.Regexp
	repl  []string
}

// NewScrubber reads this computer's name and account once.
func NewScrubber(marks *weave.SprintVisibility) *Scrubber {
	s := &Scrubber{}
	word := func(w, repl string) {
		if w = strings.TrimSpace(w); len(w) < 3 {
			return
		}
		s.words = append(s.words, regexp.MustCompile(`(?i)(^|[^A-Za-z0-9])`+regexp.QuoteMeta(w)+`($|[^A-Za-z0-9])`))
		s.repl = append(s.repl, "${1}"+repl+"${2}")
	}
	for _, dir := range []string{os.Getenv("BASHY_HOME"), os.Getenv("HOME")} {
		if dir = strings.TrimRight(dir, `/\`); len(dir) > 1 {
			s.paths = append(s.paths, dir)
		}
	}
	if dir, err := os.UserHomeDir(); err == nil && len(dir) > 1 {
		s.paths = append(s.paths, dir)
	}
	if host, err := os.Hostname(); err == nil {
		word(host, "[computer]")
		short, _, _ := strings.Cut(host, ".")
		word(short, "[computer]")
	}
	if u, err := user.Current(); err == nil {
		word(u.Username, "[account]")
	}
	word(os.Getenv("USER"), "[account]")
	word(os.Getenv("LOGNAME"), "[account]")
	if marks != nil {
		for _, w := range marks.Redact {
			word(w, "[hidden]")
		}
	}
	return s
}

// Text scrubs one string.
func (s *Scrubber) Text(v string) string {
	if v == "" {
		return v
	}
	for _, dir := range s.paths {
		for {
			i := strings.Index(v, dir)
			if i < 0 {
				break
			}
			end := i + len(dir)
			for end < len(v) && !strings.ContainsRune(" \t\n\"'<>,;)]", rune(v[end])) {
				end++
			}
			v = v[:i] + "[path]" + v[end:]
		}
	}
	v = homePathRE.ReplaceAllStringFunc(v, func(m string) string {
		if m == "~" {
			return m // a lone tilde is punctuation ("~3 points")
		}
		return "[path]"
	})
	v = emailRE.ReplaceAllString(v, "[account]")
	for i, re := range s.words {
		// Twice: two hits that share one separator.
		v = re.ReplaceAllString(re.ReplaceAllString(v, s.repl[i]), s.repl[i])
	}
	return v
}

func (s *Scrubber) value(v any) any {
	switch x := v.(type) {
	case string:
		return s.Text(x)
	case []any:
		for i := range x {
			x[i] = s.value(x[i])
		}
	case map[string]any:
		for k, val := range x {
			val = s.value(val)
			if nk := s.Text(k); nk != k {
				delete(x, k)
				k = nk
			}
			x[k] = val
		}
	}
	return v
}

// JSON scrubs every string and key of a JSON document.
func (s *Scrubber) JSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s.value(v)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ScrubInto writes the scrubbed form of in to out (a pointer to the same
// type), so a typed record can be scrubbed without a second description of
// its fields.
func (s *Scrubber) ScrubInto(in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if raw, err = s.JSON(raw); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
