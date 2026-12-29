package herald

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"github.com/qiangli/yoke/pkg/acp"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/procguard"
)

// turnRunner speaks ACP for a tool that cannot: each prompt runs the tool's own
// command once, and the tool's session id carries the conversation on.
type turnRunner struct {
	turns fleet.ToolACPTurns
	argv  []string
	ctx   context.Context
	stop  context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*turnSession
}

type turnSession struct {
	mu sync.Mutex // one turn at a time
	id string     // the tool's own session id, known after its first line
}

func newTurnRunner(turns string, argv []string) (*turnRunner, error) {
	r := &turnRunner{argv: argv, sessions: map[string]*turnSession{}}
	if err := json.Unmarshal([]byte(turns), &r.turns); err != nil {
		return nil, fmt.Errorf("acp --turns: %w", err)
	}
	if t := r.turns; t.Prompt == "" || t.Resume == "" || t.Session == "" || t.Text == "" {
		return nil, errors.New("acp --turns: needs prompt, resume, session and text; correct acp_turns of the tool in the catalog")
	}
	r.ctx, r.stop = context.WithCancel(context.Background())
	return r, nil
}

// Close stops the turns that are still running.
func (r *turnRunner) Close() {
	r.stop()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.sessions {
		s.mu.Lock() // held by a turn until its processes are gone
		s.mu.Unlock()
	}
}

func (r *turnRunner) Run(ctx context.Context, req acp.TurnRequest) (acp.TurnResponse, error) {
	prompt := promptText(req.Prompt)
	if strings.TrimSpace(prompt) == "" {
		return acp.TurnResponse{StopReason: acp.StopReasonRefusal}, nil
	}
	r.mu.Lock()
	s := r.sessions[req.SessionID]
	if s == nil {
		s = &turnSession{}
		r.sessions[req.SessionID] = s
	}
	r.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)()
	if ctx.Err() != nil {
		return cancelledResponse(ctx, ctx.Err())
	}

	args := append([]string(nil), r.argv[1:]...)
	if s.id != "" {
		args = append(args, r.turns.Resume, s.id)
	}
	// One word, so a prompt that begins with a dash is never read as an option.
	cmd := exec.Command(r.argv[0], append(args, r.turns.Prompt+"="+prompt)...)
	cmd.Dir = req.Cwd
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return acp.TurnResponse{}, err
	}
	guard, err := procguard.Arm(cmd)
	if err != nil {
		return acp.TurnResponse{}, err
	}
	err = cmd.Start()
	guard.Started(err)
	if err != nil {
		return acp.TurnResponse{}, fmt.Errorf("start %s: %w", r.argv[0], err)
	}
	unhook := context.AfterFunc(ctx, guard.Stop)
	text, answered := r.read(out, s)
	err = cmd.Wait()
	unhook()
	guard.Disarm()
	if ctx.Err() != nil {
		return cancelledResponse(ctx, ctx.Err())
	}
	if err != nil || !answered {
		why := lastLines(stderr.String(), 2000)
		if why == "" {
			why = "it said nothing"
		}
		return acp.TurnResponse{}, fmt.Errorf("the tool gave no answer (%v): %s", cmd.ProcessState, why)
	}
	return acp.TurnResponse{Text: text, StopReason: acp.StopReasonEndTurn}, nil
}

// read takes the session id from the first line that has one, so a turn that is
// stopped early still goes on in the same session, and the last answer.
func (r *turnRunner) read(out io.Reader, s *turnSession) (text string, answered bool) {
	in := bufio.NewReader(out)
	for {
		line, err := in.ReadBytes('\n')
		var fields map[string]json.RawMessage
		if json.Unmarshal(line, &fields) == nil {
			var id string
			if json.Unmarshal(fields[r.turns.Session], &id) == nil && id != "" {
				s.id = id
			}
			var said string
			if raw, ok := fields[r.turns.Text]; ok && json.Unmarshal(raw, &said) == nil {
				text, answered = said, true
			}
		}
		if err != nil {
			return text, answered
		}
	}
}

func lastLines(s string, max int) string {
	if s = strings.TrimSpace(s); len(s) > max {
		s = s[len(s)-max:]
	}
	return s
}
