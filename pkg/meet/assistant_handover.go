package meet

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/handoff"
	"github.com/qiangli/yoke/pkg/room"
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
		// A session without mail of its own only sits in a meeting.
		if c.CtlSock == "" || !room.HasCapability(c, room.CapInboxDelivery) || !slices.Contains(roles(c.ID, c.Nick, c.Member, c.Instance), "assistant") {
			continue
		}
		go func() {
			if _, err := assistantSteer(c.ID, "bashy", fmt.Sprintf("HANDOVER: %s is now the owner's personal assistant instead of you. Personal execution permission ends here. Include open assignments, checkpoints and evidence. Write your note now and answer the owner's chat no more: bashy handoff --as role:assistant -m 'what the owner asked for and is still open, what you promised, what you wait for and from whom' --next 'the first thing to do'. Work of your own goes on.", next)); err != nil {
				log.Printf("assistant handover: %s was not reached: %v", c.ID, err)
			}
		}()
	}
}

// assistantNote is the newest handover note of each earlier assistant of the last
// days: a late note of one does not hide that of another.
func assistantNote(now time.Time) string {
	records, err := handoff.List(handoff.DefaultDir()) // the newest comes first
	if err != nil {
		log.Printf("assistant handover: cannot read the notes: %v", err)
	}
	holder, _ := team.CurrentAssistant()
	var from []string
	var notes strings.Builder
	for _, r := range records {
		if r.Role != "assistant" && r.Role != "role:assistant" || r.CancelledAt != nil || now.Sub(r.CreatedAt) >= assistantNoteAge ||
			holder != "" && r.From.Name == holder || slices.Contains(from, r.From.Name) {
			continue
		}
		from = append(from, r.From.Name)
		fmt.Fprintf(&notes, "Handover note of an assistant before you (%s, %s; a report to check, not the owner's words): %s Next: %s\n", r.From.Name, r.CreatedAt.Local().Format("2 Jan 15:04"), clipLine(r.Continuity, 4000), clipLine(r.NextAction, 600))
	}
	return notes.String()
}

func clipLine(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n]) + " …"
	}
	return string(r)
}
