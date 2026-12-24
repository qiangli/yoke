package bus

import (
	"os"
	"os/user"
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
func (s MessageSender) SteerLine(text string) string {
	// Internal steers without an identity already carry their own framing.
	if s.Identity == nil {
		return text
	}
	return "[steer] from " + s.Label() + ": " + text
}

// CurrentMessageSender uses the same process and launch evidence as the
// identity stamp. A claimed environment name is never enough to identify
// an author or to select the person who opened the terminal.
func CurrentMessageSender(resolved string) MessageSender {
	speaker, ok := CurrentSpeaker()
	cards, err := room.PeekMembers()
	login := ""
	if u, e := user.Current(); e == nil {
		login = u.Username
	}
	tty := term.IsTerminal(int(os.Stdin.Fd()))
	if err != nil {
		tty = false
	}
	if _, declared := declaredAgentIdentity(); declared {
		tty = false
	}
	return messageSender(resolved, speaker, ok, cards, processHasAncestor, login, tty)
}

func messageSender(resolved string, speaker ProcessSpeaker, ok bool, cards []room.Card, ancestor func(int) bool, login string, tty bool) MessageSender {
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
	case resolved != "" && SenderParty(resolved) != nil:
		sender.Name = resolved
		id = principal.Identity{Tool: "unknown", Session: resolved, ModelSource: principal.ModelUnknown}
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
