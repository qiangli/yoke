package meet

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

// Only personal room messages reuse sessions. A poll, vote or synthesis
// remains a separate invocation with its original authority and context.
type roomQuestion struct{}

type seatKey struct{ room, member string }
type warmSeat struct {
	mu                        sync.Mutex
	session                   *chat.Session
	cancel                    context.CancelFunc
	stream                    seatStream
	created                   time.Time
	binding                   string
	readOnly, unsafe, noTrust bool
}

var warmSeats sync.Map // seatKey -> *warmSeat

// A session writes for its whole life. Forward only this turn's bytes to
// this turn's live writer. Detaching waits for a pending write to finish.
type seatStream struct {
	mu  sync.Mutex
	out io.Writer
}

func (s *seatStream) attach(w io.Writer) {
	s.mu.Lock()
	s.out = w
	s.mu.Unlock()
}

func (s *seatStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out == nil {
		return len(p), nil
	}
	return s.out.Write(p)
}

func (seat *warmSeat) stop() {
	if seat.cancel != nil {
		seat.cancel()
		seat.cancel = nil
	}
	if seat.session != nil {
		seat.session.Close()
		seat.session = nil
	}
}

func dropWarm(roomID, member string) {
	warmSeats.Range(func(k, v any) bool {
		key := k.(seatKey)
		if (roomID == "" || roomID == key.room) && (member == "" || member == key.member) && warmSeats.CompareAndDelete(k, v) {
			seat := v.(*warmSeat)
			seat.mu.Lock()
			seat.stop()
			seat.mu.Unlock()
		}
		return true
	})
}

func warmTurn(ctx context.Context, st *State, name, prompt string, live *liveWriter, budget time.Duration) (string, error) {
	key := seatKey{st.ID, fleet.MemberKey(name)}
	entry, _ := warmSeats.LoadOrStore(key, &warmSeat{})
	seat := entry.(*warmSeat)
	seat.mu.Lock()
	defer seat.mu.Unlock()
	seat.stream.attach(live)
	defer seat.stream.attach(nil)
	readOnly, unsafe, groupStrict := turnAuthorityFor(st)
	if groupStrict {
		if err := verifyGroupReadOnlyLaunch(name, true); err != nil {
			seat.stop()
			warmSeats.CompareAndDelete(key, seat)
			return "", err
		}
	}
	binding := name
	if a, ok := fleet.New().Agent(name); ok {
		binding = a.MatrixKey()
	}
	if seat.session != nil && (!seat.session.Live() || seat.binding != binding || seat.readOnly != readOnly || seat.unsafe != unsafe || seat.noTrust != groupStrict || !seat.created.Equal(st.Created)) {
		seat.stop()
	}
	turn, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var err error
	if seat.session == nil {
		seat.created, seat.binding, seat.readOnly, seat.unsafe, seat.noTrust = st.Created, binding, readOnly, unsafe, groupStrict
		// The request owns startup and this turn, never the following turn.
		lifetime, stop := context.WithCancel(context.WithoutCancel(ctx))
		seat.cancel = stop
		abort := context.AfterFunc(turn, stop)
		seat.session, err = startTurnSession(lifetime, name, chat.SessionOptions{
			RoomID: st.ID, Mode: "meet-room", Task: st.ID, Prompt: prompt, Cwd: st.Cwd, Stream: &seat.stream, ReadOnly: readOnly, AllowUnsafe: unsafe, NoTrust: groupStrict, KillOnParentExit: true, OpeningSendOnce: true,
		})
		abort()
	} else {
		// Discard output between turns, including any newly drawn prompt.
		seat.session.Turn()
		err = seat.session.Say(prompt)
	}
	if err == nil {
		live.setCtlSock(seat.session.CtlSock)
		err = seat.session.WaitIdle(turn, turnQuiet)
	}
	if err != nil {
		seat.stop()
		warmSeats.CompareAndDelete(key, seat)
		return "", err
	}
	answer := seat.session.Turn()
	if !seat.session.Live() {
		_, err = seat.session.Wait()
		seat.stop()
		warmSeats.CompareAndDelete(key, seat)
	}
	return answer, err
}
