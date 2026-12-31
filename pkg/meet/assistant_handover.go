package meet

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/handoff"
	"github.com/qiangli/yoke/pkg/team"
)

// assistantNoteAge: an older note describes work that is long over.
const assistantNoteAge = 7 * 24 * time.Hour

var assistantSteer = chat.SteerSystem

// askAssistantForNote tells every live session of the member who had the seat
// to write down what the chat does not show. roles are those from before the
// change. The seat has changed already: a silent predecessor must not keep the
// owner from choosing another one.
func askAssistantForNote(roles func(...string) []string, next string) {
	cards, err := todayCards()
	if err != nil {
		log.Printf("assistant handover: cannot look for the old one: %v", err)
		return
	}
	for _, c := range cards {
		if c.CtlSock == "" || !slices.Contains(roles(c.ID, c.Nick, c.Member, c.Instance), "assistant") {
			continue
		}
		go func() {
			if _, err := assistantSteer(c.ID, "bashy", fmt.Sprintf("HANDOVER: %s is now the owner's personal assistant instead of you. Write your note now and answer the owner's chat no more: bashy handoff --as role:assistant -m 'what the owner asked for and is still open, what you promised, what you wait for and from whom' --next 'the first thing to do'. Work of your own goes on.", next)); err != nil {
				log.Printf("assistant handover: %s was not reached: %v", c.ID, err)
			}
		}()
	}
}

// assistantNote is the newest handover note of the seat, for every assistant
// that did not write it.
func assistantNote(now time.Time) string {
	records, err := handoff.List(handoff.DefaultDir())
	if err != nil {
		log.Printf("assistant handover: cannot read the notes: %v", err)
	}
	i := slices.IndexFunc(records, func(r *handoff.Record) bool { // the newest comes first
		return (r.Role == "assistant" || r.Role == "role:assistant") && r.CancelledAt == nil && now.Sub(r.CreatedAt) < assistantNoteAge
	})
	if i < 0 {
		return ""
	}
	last := records[i]
	holder, _ := team.CurrentAssistant()
	if holder != "" && last.From.Name == holder {
		return ""
	}
	return fmt.Sprintf("Handover note of the assistant before you (%s, %s; a report to check, not the owner's words): %s Next: %s\n", last.From.Name, last.CreatedAt.Local().Format("2 Jan 15:04"), clipLine(last.Continuity, 4000), clipLine(last.NextAction, 600))
}

func clipLine(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n]) + " …"
	}
	return string(r)
}
