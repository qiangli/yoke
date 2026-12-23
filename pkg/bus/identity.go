package bus

// The shared agent identity stamped on authored records (story
// 796c59f7110d, contract A-42..A-45). Derivation follows the speaker
// rule's own evidence — the process tree and the live launch records
// (room cards) — and never an environment name or an agent's own claim:
// a variable can be set to anything, an ancestor process and a launch
// record cannot. The result is attribution only (see pkg/principal).

import (
	"os/user"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// CurrentIdentity derives the identity of the calling session. The
// second result is false when nothing at all is known.
func CurrentIdentity() (principal.Identity, bool) {
	speaker, hasSpeaker := CurrentSpeaker()
	cards, _ := room.PeekMembers()
	login := ""
	if u, err := user.Current(); err == nil {
		login = u.Username
	}
	return identityFor(speaker, hasSpeaker, cards, processHasAncestor, login)
}

var sprintContext = regexp.MustCompile(`^sprint \d+$`)

// identityFor is the pure derivation, seamed for tests: speaker is the
// process-tree speaker, cards the live launch records, ancestor reports
// whether this process descends from a pid, login the local account.
func identityFor(speaker ProcessSpeaker, hasSpeaker bool, cards []room.Card, ancestor func(int) bool, login string) (principal.Identity, bool) {
	card := ancestorCard(cards, ancestor)

	var id principal.Identity
	if card != nil {
		id = IdentityForCard(*card, cards, login)
	}

	if hasSpeaker {
		switch {
		case speaker.Channel == "service":
			if id.Agent() == "" && len(id.StartedBy) == 0 {
				return principal.Identity{StartedBy: []principal.Starter{{Kind: "service", Name: speaker.Name}}}, speaker.Name != ""
			}
		case speaker.Channel != "":
			// Attended: the person speaks through the tool. The card,
			// when one exists, refines tool/model/session; the starter
			// is the person who opened it.
			if id.Tool == "" {
				id.Tool, id.ModelSource = speaker.Channel, principal.ModelUnknown
			}
			if id.Session == "" {
				if uid, ok := principal.SelfInstanceUUID(); ok {
					id.Session = speaker.Channel + "-" + strings.ReplaceAll(uid, "-", "")[:8]
				}
			}
			id.StartedBy = []principal.Starter{{Kind: starterKindForPerson(speaker.Name, login), Name: speaker.Name}}
			return id, true
		default:
			// A roster member speaking for itself (dispatcher launch).
			if id.Agent() == "" && speaker.Name != "" {
				if ag, ok := FleetAgentLookup(speaker.Name); ok && ag.Tool != "" {
					id.Tool, id.Model, id.ModelSource = ag.Tool, ag.Model, principal.ModelDeclared
				}
			}
			if id.Agent() != "" {
				return id, true
			}
		}
	}

	if id.Agent() != "" {
		return id, true
	}
	if login != "" {
		// An ordinary shell: the person, and no agent.
		return principal.Identity{StartedBy: []principal.Starter{{Kind: "owner", Name: login}}}, true
	}
	return principal.Identity{}, false
}

// ancestorCard finds the live launch record this process descends from,
// preferring a dispatcher member card over a plain session card.
func ancestorCard(cards []room.Card, ancestor func(int) bool) *room.Card {
	var fallback *room.Card
	for i := range cards {
		c := &cards[i]
		hit := false
		for _, pid := range []int{c.OwnerPID, c.PID, c.HarnessPID} {
			if pid > 0 && ancestor(pid) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		if c.Member != "" {
			return c
		}
		if fallback == nil {
			fallback = c
		}
	}
	return fallback
}


// starterChain walks who launched this session, then who launched them,
// keeping every link. A principal with no card behind it is the end of
// the recorded chain: the owner when it is the local account, another
// person otherwise.
func starterChain(card room.Card, cards []room.Card, login string) []principal.Starter {
	var chain []principal.Starter
	seen := map[string]bool{}
	cur := card
	for depth := 0; depth < 8; depth++ {
		name := strings.TrimSpace(cur.Principal)
		if name == "" || seen[name] {
			break
		}
		seen[name] = true
		link := principal.Starter{Name: name, Kind: "person"}
		if sc := findCard(cards, name); sc != nil {
			link.Kind = starterKind(*sc)
			if sprintContext.MatchString(strings.TrimSpace(cur.Task)) {
				link.Context = strings.TrimSpace(cur.Task)
			}
			chain = append(chain, link)
			cur = *sc
			continue
		}
		link.Kind = starterKindForPerson(name, login)
		chain = append(chain, link)
		break
	}
	return chain
}

func findCard(cards []room.Card, name string) *room.Card {
	for i := range cards {
		if cards[i].Member == name || cards[i].ID == name {
			return &cards[i]
		}
	}
	return nil
}

// starterKind names a starter session by the role it was launched
// under, in the contract's vocabulary.
func starterKind(c room.Card) string {
	switch strings.ToLower(strings.TrimSpace(c.Role)) {
	case "conductor", "manager", "sprint manager", "sprint-manager":
		return "manager"
	case "steward":
		return "steward"
	case "supervisor":
		return "supervisor"
	case "assistant", "personal assistant", "personal-assistant":
		return "assistant"
	case "worker":
		return "worker"
	}
	if c.Mode == "weave" || c.Mode == "foreman" {
		return "worker"
	}
	if c.Member != "" {
		return "agent"
	}
	return "person"
}

func starterKindForPerson(name, login string) string {
	if login != "" && strings.EqualFold(name, login) {
		return "owner"
	}
	return "person"
}

// stampIdentity returns the calling session's identity for a record
// being written now, or nil when nothing is known (the record then
// carries no identity and prints exactly as records always have).
func stampIdentity() *principal.Identity {
	id, ok := CurrentIdentity()
	if !ok || id.String() == "" {
		return nil
	}
	return &id
}

// IdentityForCard builds the shared identity for one live session card:
// the agent as tool:model (observed from the card, declared from its
// binding or the catalog, or unknown — never guessed), its session id,
// and who started it. A card that leaves Principal empty is a session a
// person opened on this host, so its starter is the host account.
func IdentityForCard(c room.Card, cards []room.Card, login string) principal.Identity {
	var id principal.Identity
	id.Tool = strings.TrimSpace(c.Tool)
	switch {
	case strings.TrimSpace(c.Model) != "":
		id.Model, id.ModelSource = strings.TrimSpace(c.Model), principal.ModelObserved
	default:
		if b := strings.TrimSpace(c.Binding); b != "" {
			if bt, bm, ok := strings.Cut(b, ":"); ok {
				if id.Tool == "" {
					id.Tool = strings.TrimSpace(bt)
				}
				if bm = strings.TrimSpace(bm); bm != "" {
					id.Model, id.ModelSource = bm, principal.ModelDeclared
				}
			}
		}
	}
	if id.Model == "" && c.Member != "" {
		if ag, ok := FleetAgentLookup(c.Member); ok {
			if id.Tool == "" {
				id.Tool = ag.Tool
			}
			if ag.Model != "" {
				id.Model, id.ModelSource = ag.Model, principal.ModelDeclared
			}
		}
	}
	if id.Model == "" && id.Tool != "" {
		id.ModelSource = principal.ModelUnknown
	}
	id.Session = c.ID
	id.StartedBy = starterChain(c, cards, login)
	if len(id.StartedBy) == 0 && strings.TrimSpace(c.Principal) == "" && login != "" {
		id.StartedBy = []principal.Starter{{Kind: "owner", Name: login}}
	}
	return id
}
