package meet

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/qiangli/yoke/pkg/chat"
)

func postRecipient(to, text string) (string, string) {
	fields := strings.Fields(text)
	if len(fields) > 1 && len(fields[0]) > 1 && fields[0][0] == '@' {
		return strings.TrimRight(fields[0], ",:"), strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), fields[0]))
	}
	return to, text
}

// Serialize successive posts in one room without blocking the receipt or
// polling the transcript. Different rooms and different seats run in parallel.
var pendingAnswers sync.Map // room ID -> completion channel of the last post

func queueAnswer(id string) (wait, finish func()) {
	done := make(chan struct{})
	previous, queued := pendingAnswers.Swap(id, done)
	return func() {
			if queued {
				<-previous.(chan struct{})
			}
		}, func() {
			close(done)
			pendingAnswers.CompareAndDelete(id, done)
		}
}

// answerPost starts the room's answers to a post and returns a function that
// blocks until they are recorded. The HTTP surface ignores it — its delivery
// lives in the serve process — while the CLI waits, because a command that
// exits has no process left to deliver with.
type chatOwnerKey struct{}

func chatOwnerSpeaker(ctx context.Context) (string, bool) {
	s, ok := ctx.Value(chatOwnerKey{}).(string)
	return s, ok
}

func answerPost(st *State, ev Event) func() {
	return answerPostFor(st, ev, false)
}

func answerPostFor(st *State, ev Event, allowLive bool) func() {
	if st.Status != "open" || len(st.Participants) == 0 {
		return nil
	}
	targets := st.Participants
	isChat := st.chat()
	if isChat {
		// A-237: in a chat room only a PERSON's message may start an agent
		// turn, and only the distinct names of its To line answer. A Cc name
		// is a reader, an agent's reply starts nothing, and a To line that
		// repeats a name answers once.
		if ev.Kind != "human" || !st.humanAttendee(ev.Speaker) {
			return nil
		}
		targets = chatTurnTargets(st, ev)
		if len(targets) == 0 {
			return nil
		}
	} else if ev.To != "" && !isAllSeats(ev.To) {
		target, ok := resolveParticipantSeat(st, ev.To)
		if !ok {
			return nil // human recipient or a late-bound mailbox
		}
		targets = []string{target}
	}
	wait, finish := queueAnswer(st.ID)
	runner := apiRunner
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer finish()
		wait()
		lease, err := acquireRunLease(st.ID)
		if err != nil {
			_, _ = recordFull(st, Event{Round: st.Round, Speaker: otelServiceName, Kind: "note", ReplyTo: ev.ID, Text: err.Error()})
			return
		}
		defer lease.Release()
		current, err := loadState(st.ID)
		if err != nil || current.Status != "open" {
			return
		}
		var mu sync.Mutex
		var failed []string
		var timedOut []string
		var replies sync.WaitGroup
		for _, name := range targets {
			if _, ok := resolveParticipantSeat(current, name); !ok {
				continue
			}
			replies.Go(func() {
				turnCtx := context.Background()
				if isChat && allowLive {
					turnCtx = context.WithValue(turnCtx, chatOwnerKey{}, ev.Speaker)
				}
				// Only the one-shot path requests a runner. Give it the
				// same visible acknowledgement as a live delivery, even
				// when the observer misses the transient speaking frame.
				answer, aerr := answerAddressFor(turnCtx, current, name, ev.ID, ev.Text, func() chat.Runner {
					if !isChat && len(targets) > 1 {
						_, _ = record(current, "note", otelServiceName, "", "starting a turn for "+name)
					}
					return runner()
				})
				// A-260: an addressee whose turn timed out gets its own clean
				// timeout note without duplicating A-243's generic stop note.
				// A-243: any other stopped addressee is named in ONE room note
				// after the others finish, without the failure's private details.
				if isChat && (answer.Status == statusTimeout || errors.Is(aerr, context.DeadlineExceeded)) {
					mu.Lock()
					timedOut = append(timedOut, name)
					mu.Unlock()
				} else if isChat && (aerr != nil || answer.Status == statusError) {
					mu.Lock()
					failed = append(failed, name)
					mu.Unlock()
				}
			})
		}
		replies.Wait()
		if isChat {
			mu.Lock()
			timeoutNames := append([]string(nil), timedOut...)
			names := append([]string(nil), failed...)
			mu.Unlock()
			if len(timeoutNames) > 0 {
				_, _ = recordFull(current, Event{Round: current.Round, Speaker: otelServiceName, Kind: "note", ReplyTo: ev.ID, Text: chatTimeoutNote(timeoutNames)})
			}
			if len(names) > 0 {
				_, _ = recordFull(current, Event{Round: current.Round, Speaker: otelServiceName, Kind: "note", ReplyTo: ev.ID, Text: chatFailedNote(names)})
			}
		}
	}()
	return func() { <-done }
}
