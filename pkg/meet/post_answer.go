package meet

import (
	"context"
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

func answerPost(st *State, ev Event) {
	if st.Status != "open" || len(st.Participants) == 0 {
		return
	}
	targets := st.Participants
	if ev.To != "" && !isAllSeats(ev.To) {
		target, ok := resolveParticipantSeat(st, ev.To)
		if !ok {
			return // human recipient or a late-bound mailbox
		}
		targets = []string{target}
	}
	wait, finish := queueAnswer(st.ID)
	runner := apiRunner
	go func() {
		defer finish()
		wait()
		lease, err := acquireRunLease(st.ID)
		if err != nil {
			_, _ = record(st, "note", otelServiceName, "", err.Error())
			return
		}
		defer lease.Release()
		current, err := loadState(st.ID)
		if err != nil || current.Status != "open" {
			return
		}
		var replies sync.WaitGroup
		for _, name := range targets {
			if _, ok := resolveParticipantSeat(current, name); !ok {
				continue
			}
			replies.Go(func() {
				// Only the one-shot path requests a runner. Give it the
				// same visible acknowledgement as a live delivery, even
				// when the observer misses the transient speaking frame.
				_, _ = answerAddress(context.Background(), current, name, ev.Text, func() chat.Runner {
					if len(targets) > 1 {
						_, _ = record(current, "note", otelServiceName, "", "starting a turn for "+name)
					}
					return runner()
				})
			})
		}
		replies.Wait()
	}()
}
