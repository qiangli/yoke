package chat

import (
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/room"
)

// An answered needs request continues its requester's live session (Sprint
// 938, story 13ce8497): pkg/ask builds the one fixed-format line, and this is
// the steer of `bashy chat steer` that carries it, with the same refusal of a
// session showing a trust, sign-in or approval prompt. It never waits for the
// session's turn, so an answer is never held up by the session it continues.
func init() { ask.SteerRequester = steerAnswer }

func steerAnswer(session, from, line string) error {
	c, live, err := room.Find(session)
	if err != nil {
		return err
	}
	if !live || c.ID != session || !SteerableCard(c) {
		return ask.ErrNotSteerable
	}
	if err := checkSessionPrompt(c); err != nil {
		return err
	}
	_, err = steerCard(c, from, line, steerSystemSend, nil)
	return err
}
