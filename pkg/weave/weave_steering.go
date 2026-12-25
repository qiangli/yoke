package weave

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
)

// The presence card carrying the socket must name the same immutable instance
// as mailbox delivery. Keep the model binding separate from this identity.
func weaveSteeringPrincipal(it *weaveItem) string {
	if it.Instance != "" {
		return "instance:" + it.Instance
	}
	if it.LaunchSpec != nil {
		return it.LaunchSpec.Agent
	}
	return ""
}

// The run keeps its mailbox across wrapper exits and resumes. Queue-local
// issue numbers alone collide across repositories.
func weaveSteerInbox(it *weaveItem) string {
	return fmt.Sprintf("weave-steer-%d-%d", it.ID, it.Created.UnixNano())
}

// Replay directed input without consuming mailbox cursors: constructing argv
// is not proof that a child started or read it. Comments and mail remain durable
// if launch fails, or if the worker itself read its inbox before being resumed.
func weaveResumePrompt(it *weaveItem) (string, int64, error) {
	body := it.Body
	if strings.TrimSpace(body) == "" {
		body = it.Title
	}
	var thread strings.Builder
	for _, c := range it.Comments {
		if c.Kind == "system" || strings.TrimSpace(c.Body) == "" {
			continue
		}
		fmt.Fprintf(&thread, "\n[%s] %s (%s): %s\n", c.At.UTC().Format(time.RFC3339), c.Author, c.Kind, c.Body)
	}
	runInbox := weaveSteerInbox(it)
	replayedThrough := bus.SeenSeq(runInbox)
	readers := []string{runInbox}
	if it.Instance != "" {
		readers = append(readers, it.Instance)
	}
	if it.LaunchSpec != nil && it.LaunchSpec.Agent != "" {
		readers = append(readers, it.LaunchSpec.Agent)
	}
	posts, err := bus.Posts()
	if err != nil {
		return "", 0, fmt.Errorf("read resume steering: %w", err)
	}
	for _, p := range posts {
		if p.Directed(runInbox) && p.Seq <= replayedThrough {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, p.At)
		if err != nil || at.Before(it.Created.Truncate(time.Second)) {
			continue
		}
		for _, reader := range readers {
			if p.Directed(reader) && (reader != runInbox || p.Steer) {
				if reader == runInbox {
					replayedThrough = p.Seq
				}
				fmt.Fprintf(&thread, "\n[mb:%d] %s: %s\n", p.Seq, (bus.MessageSender{Name: p.From, Identity: p.Identity}).Label(), p.Body)
				break
			}
		}
	}
	if thread.Len() > 0 {
		body += "\n\n---\nWEAVE STEERING AND REVIEW\nIncorporate the following run input before resubmitting. Resolve any conflicting instructions explicitly.\n" + thread.String()
	}
	return body, replayedThrough, nil
}

// Codex exec and Muse exec run a single prompt even under a PTY.
// Check the actual launch recipe:
// a tool having a separate steer_exec does not make its exec steerable.
// Other tools (including streaming-input launches) retain their transport.
func weaveHeadlessExec(spec *weaveLaunchSpec) bool {
	if spec == nil {
		return false
	}
	name := strings.TrimSuffix(filepath.Base(spec.Tool), ".exe")
	if name != "codex" && name != "muse" && spec.Agent != "" {
		cat := fleetCatalog()
		if a, ok := cat.Agent(spec.Agent); ok {
			name = a.Tool
		} else {
			name, _, _ = strings.Cut(spec.Agent, ":")
		}
	}
	if name != "codex" && name != "muse" {
		return false
	}
	for i := 0; i < len(spec.Argv); i++ {
		arg := spec.Argv[i]
		switch arg {
		case "--":
			return false // subsequent text is a prompt, not a subcommand
		case "-c", "--config", "-m", "--model", "-p", "--profile", "-C", "--cd", "-s", "--sandbox", "-a", "--ask-for-approval", "--add-dir", "--enable", "--disable", "--local-provider":
			i++
		default:
			if !strings.HasPrefix(arg, "-") {
				return arg == "exec"
			}
		}
	}
	return false
}

// A socket write is transport delivery, not proof of model incorporation.
// Always persist the comment before attempting this best-effort live push.
func weavePushComment(it *weaveItem, body string, send func(string, string) error) bool {
	if weaveHeadlessExec(it.LaunchSpec) {
		return false
	}
	if it.State != "working" || it.WrapperPid == 0 || !pidAlive(it.WrapperPid) || it.CtlSock == "" {
		return false
	}
	return send(it.CtlSock, agentpty.TextFrame(body)) == nil
}

// Seams for tests; the rule itself is tested in pkg/chat.
var (
	maySteer     = chat.MaySteer
	steerChecked = chat.Steer
)

// weaveMaySteer asks before a line is saved, for a live run by its session and
// for a stopped one by its own record: a saved line is replayed on resume.
func weaveMaySteer(it *weaveItem) error {
	if it.CtlSock != "" && it.State == "working" && pidAlive(it.WrapperPid) {
		return agentpty.Guard(it.CtlSock)
	}
	return maySteer(room.Card{
		ID: fmt.Sprintf("weave-%d", it.ID), Instance: it.Instance,
		LaunchedBy: it.LaunchedBy, LaunchStart: it.LaunchStart,
	})
}

// weaveSteerRun saves prose for resume before attempting live delivery.
// Refuse a recycled slot or a different launch observed since the read.
func weaveSteerRun(dir string, it *weaveItem, author, text string, send func(string, string) error) (bool, error) {
	err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		fresh := findWeaveItem(q, it.ID)
		if fresh == nil || !fresh.Created.Equal(it.Created) || !fresh.StartedAt.Equal(it.StartedAt) || fresh.State != it.State {
			return fmt.Errorf("run #%d changed before steering", it.ID)
		}
		weaveAppendComment(fresh, author, "steering", text)
		it = fresh
		return nil
	})
	if err != nil {
		return false, err
	}
	return weavePushComment(it, text, send), nil
}
