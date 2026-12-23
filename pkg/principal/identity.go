package principal

// One identity form for every record (story 796c59f7110d, contract
// A-42..A-45). Every authored record answers two questions the same way:
//
//	AGENT:      which agent acted, as tool:model, with its session id
//	STARTED BY: who started it, as KIND:NAME, keeping every chain link
//
// It is attribution only. It never establishes a speaker, never replaces
// one, and never satisfies a person-only action: the speaker rule (an
// attended session speaks as the person who opened it) is decided
// elsewhere, and these fields only say through which agent they spoke.
// The starter is derived from the process tree and the launch record by
// the caller (pkg/bus), never from an environment name or the agent's
// own claim. A model bashy cannot see is recorded as unknown with its
// source, never guessed; a model outside the catalog is shown as
// declared.

import "strings"

// Model sources: how the model on an Identity was learned.
const (
	ModelObserved = "observed" // a live launch record states it
	ModelDeclared = "declared" // a catalog or launch declaration states it
	ModelUnknown  = "unknown"  // nobody stated it; never guessed
)

// Starter is one link of a who-started-it chain: the immediate starter
// first, then who started them, and so on.
type Starter struct {
	Kind    string `json:"kind"` // owner | person | manager | steward | supervisor | assistant | worker | service | agent
	Name    string `json:"name"`
	Context string `json:"context,omitempty"` // e.g. "sprint 963"
}

// Identity is the shared value stamped on authored records (board
// posts, sprint comments, and later the other surfaces).
type Identity struct {
	Tool        string    `json:"tool,omitempty"`
	Model       string    `json:"model,omitempty"`
	ModelSource string    `json:"model_source,omitempty"` // observed | declared | unknown
	Session     string    `json:"session,omitempty"`
	StartedBy   []Starter `json:"started_by,omitempty"`
}

// Agent renders the acting agent as tool:model. Empty when no agent
// acted (an ordinary shell). An unseen model renders as unknown.
func (id Identity) Agent() string {
	if strings.TrimSpace(id.Tool) == "" {
		return ""
	}
	model := strings.TrimSpace(id.Model)
	if model == "" {
		model = "unknown"
	}
	return id.Tool + ":" + model
}

// Chain renders the starter chain: "manager:NAME (sprint 963) → owner:NAME".
func (id Identity) Chain() string {
	links := make([]string, 0, len(id.StartedBy))
	for _, s := range id.StartedBy {
		if strings.TrimSpace(s.Name) == "" {
			continue
		}
		kind := strings.TrimSpace(s.Kind)
		if kind == "" {
			kind = "person"
		}
		link := kind + ":" + s.Name
		if strings.TrimSpace(s.Context) != "" {
			link += " (" + s.Context + ")"
		}
		links = append(links, link)
	}
	return strings.Join(links, " → ")
}

// String is the one printer every surface uses:
//
//	"agy:helium (session agy-12345678), started by owner:NAME"
//	"codex:gpt6.3-astra (session weave-9), started by manager:NAME (sprint 963) → owner:NAME"
//	"owner:NAME"                         (ordinary shell: the person, no agent)
//	""                                   (nothing known: old records print as before)
func (id Identity) String() string {
	chain := id.Chain()
	if agent := id.Agent(); agent != "" {
		s := agent
		if strings.TrimSpace(id.Session) != "" {
			s += " (session " + id.Session + ")"
		}
		if chain != "" {
			s += ", started by " + chain
		}
		return s
	}
	return chain
}
