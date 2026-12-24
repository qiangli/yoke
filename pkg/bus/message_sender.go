package bus

import (
	"os"
	"os/user"
	"regexp"
	"strings"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"golang.org/x/term"
)

// MessageSender is display and audit data. It must never decide authority,
// validate --as or replace the authenticated principal on a transport.
type MessageSender struct {
	Name     string
	Identity *principal.Identity
}

func (s MessageSender) Label() string {
	if s.Identity != nil && s.Identity.Agent() != "" {
		return s.Name + " [" + s.Identity.String() + "]"
	}
	return s.Name
}

// A native command must be the entire input line. A path or a multiline
// message that happens to begin with a slash remains attributed prose.
var slashCommand = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9_-]*(?:[ \t][^\r\n]*)?$`)

func (s MessageSender) SteerLine(text string) string {
	// Internal steers without an identity already carry their own framing.
	if s.Identity == nil || slashCommand.MatchString(text) {
		return text
	}
	return "[steer] from " + s.Label() + ": " + text
}

// CurrentMessageSender uses the same process and launch evidence as the
// identity stamp. A claimed environment name is never enough to identify
// an author or to select the person who opened the terminal.
func CurrentMessageSender(resolved string) MessageSender {
	return currentMessageSender(resolved, false)
}

func currentMessageSender(resolved string, explicit bool) MessageSender {
	speaker, ok := CurrentSpeaker()
	cards, err := room.PeekMembers()
	login := ""
	if u, e := user.Current(); e == nil {
		login = u.Username
	}
	// ResolveAuthoredActor has already verified the instance or accepted
	// --as. Do not let another card sharing an ancestor supply its stamp.
	if resolved != "" {
		party := SenderParty(resolved)
		registered := false
		if !ok && party == nil {
			_, registered = resolveAgentName(resolved)
		}
		if explicit || party != nil || registered || ok && speaker.Channel == "" {
			return provenSender(resolved, party, cards, login)
		}
	}
	tty := term.IsTerminal(int(os.Stdin.Fd()))
	if err != nil {
		tty = false
	}
	if _, declared := declaredAgentIdentity(); declared {
		tty = false
	}
	return messageSender(speaker, ok, cards, processHasAncestor, login, tty)
}

func provenSender(name string, party *Party, cards []room.Card, login string) MessageSender {
	var id principal.Identity
	card := findCard(cards, name)
	if party != nil {
		card = findCard(cards, "instance:"+party.UUID)
		if card == nil {
			for i, c := range cards {
				if uuid, ok := ExplicitInstanceID(c.Principal); ok && uuid == party.UUID {
					card = &cards[i]
					break
				}
			}
		}
	}
	if card != nil {
		id = IdentityForCard(*card, cards, login)
	} else if party != nil {
		id = principal.Identity{Session: "instance:" + party.UUID, Tool: "unknown", ModelSource: principal.ModelUnknown}
	}
	if id.Agent() != "" && len(id.StartedBy) == 0 {
		id.StartedBy = []principal.Starter{{Kind: "starter", Name: "unknown"}}
	}
	return MessageSender{Name: name, Identity: &id}
}

func messageSender(speaker ProcessSpeaker, ok bool, cards []room.Card, ancestor func(int) bool, login string, tty bool) MessageSender {
	// A shell presence can be newer than its enclosing launch. Prefer
	// the launch when both are ancestors of this command.
	if card := ancestorCard(cards, ancestor); card != nil && strings.HasPrefix(card.ID, "shell:") {
		for i, c := range cards {
			if !strings.HasPrefix(c.ID, "shell:") && c.Tool != "" && ancestorCard(cards[i:i+1], ancestor) != nil {
				cards = append([]room.Card{c}, cards...)
				break
			}
		}
	}
	id, _ := identityFor(speaker, ok, cards, ancestor, login)
	sender := MessageSender{Identity: &id}
	switch {
	case ok && speaker.Channel == "service":
		sender.Name = speaker.Name
	case ok && speaker.Channel == "" && speaker.Name != "":
		sender.Name = speaker.Name
		if id.Agent() == "" {
			id = principal.Identity{Tool: "unknown", Session: speaker.Name, ModelSource: principal.ModelUnknown}
		}
	case id.Agent() != "":
		sender.Name = id.Session
		if strings.HasPrefix(id.Session, "instance:") {
			if party := SenderParty(id.Session); party != nil && party.Label != "" {
				sender.Name = party.Label
			}
		}
		if sender.Name == "" || sender.Name == login || strings.HasPrefix(sender.Name, "shell:") {
			sender.Name = id.Agent()
		}
	case tty && login != "":
		sender.Name = login
	default:
		return MessageSender{Name: "unknown", Identity: &principal.Identity{}}
	}
	if id.Agent() != "" && len(id.StartedBy) == 0 {
		id.StartedBy = []principal.Starter{{Kind: "starter", Name: "unknown"}}
	}
	return sender
}
