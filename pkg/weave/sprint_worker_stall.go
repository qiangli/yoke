package weave

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/spf13/cobra"
)

// Persist on the existing run link so a new manager can resume the ladder.
type sprintWorkerProgress struct {
	Born      time.Time `json:"born"`
	Started   time.Time `json:"started"`
	State     string    `json:"state"`
	Output    time.Time `json:"last_output,omitzero"`
	Bytes     int64     `json:"output_bytes,omitempty"`
	Workspace time.Time `json:"last_workspace_change,omitzero"`
	Rung      string    `json:"rung,omitempty"`
}

func workerObservation(dir string, run *weaveItem) (p sprintWorkerProgress, logPath string, err error) {
	p = sprintWorkerProgress{Born: run.Created.UTC(), Started: run.StartedAt.UTC(), State: run.State}
	logPath = run.LogPath
	if logPath == "" {
		logPath = filepath.Join(dir, "logs", fmt.Sprintf("issue-%d.log", run.ID))
	}
	info, err := os.Stat(logPath)
	if err != nil && !os.IsNotExist(err) {
		return p, logPath, err
	}
	if err == nil && info.Size() > 0 && !info.ModTime().Before(p.Started) {
		// The wrapper writes launch metadata before the first worker byte, and
		// appends a new launch marker when a previous attempt resumes.
		tail := weaveReadThrottleLogTail(logPath)
		if pos := strings.LastIndex(tail, "[weave] launch started at="); pos >= 0 && (pos == 0 || tail[pos-1] == '\n') {
			_, tail, _ = strings.Cut(tail[pos:], "\n")
			if strings.HasPrefix(tail, "[weave] structured events path=") {
				_, tail, _ = strings.Cut(tail, "\n")
			}
		}
		if tail != "" {
			p.Output = info.ModTime().UTC()
			p.Bytes = info.Size()
		}
	}
	if run.Workspace == "" {
		return p, logPath, nil
	}
	// Directory mtimes cover deletions; the HEAD reflog covers empty commits.
	err = filepath.WalkDir(run.Workspace, func(path string, d fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			if info, e := os.Stat(filepath.Join(path, "logs", "HEAD")); e == nil && info.ModTime().After(p.Workspace) {
				p.Workspace = info.ModTime().UTC()
			}
			return filepath.SkipDir
		}
		info, e := d.Info()
		if os.IsNotExist(e) {
			return nil
		}
		if e != nil {
			return e
		}
		if info.ModTime().After(p.Workspace) {
			p.Workspace = info.ModTime().UTC()
		}
		return nil
	})
	return p, logPath, err
}

func workerFinding(run *weaveItem, path string) string {
	var findings []string
	if run.WrapperPid <= 0 || !pidAlive(run.WrapperPid) {
		findings = append(findings, "worker process gone or unregistered")
	}
	tail := strings.ToLower(weaveReadThrottleLogTail(path))
	if gate := classifyGate(tail); gate.Kind != GateNone {
		findings = append(findings, string(gate.Kind)+" prompt waiting")
	}
	for _, word := range []string{"approval required", "waiting for approval", "quota", "rate limit", "error", "fatal"} {
		if strings.Contains(tail, word) {
			findings = append(findings, word)
		}
	}
	if len(findings) == 0 {
		return "process live; no prompt, quota or error found in the log tail"
	}
	return strings.Join(findings, ", ")
}

// CheckSprintWorkerStalls advances at most one rung per linked working run.
func CheckSprintWorkerStalls(cmd *cobra.Command, id int64, now time.Time, flagFresh, flagClaimed time.Duration) error {
	if flagFresh < 0 || flagClaimed < 0 {
		return fmt.Errorf("stall thresholds must be positive")
	}
	board, err := sprintStoreDir()
	if err != nil {
		return err
	}
	lock, err := lockfile.TryAcquire(filepath.Join(board, fmt.Sprintf("worker-monitor-%d.lock", id)), lockfile.Holder{Intent: "check sprint workers"})
	if errors.Is(err, lockfile.ErrHeld) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()
	q, err := loadWeaveQueue(board)
	if err != nil {
		return err
	}
	s := findWeaveStory(q, id)
	if s == nil {
		return fmt.Errorf("sprint #%d not found", id)
	}
	if !sprintColumnOpen(s.Column) {
		return nil
	}
	if err := authorizeSprintLeaseToken(cmd, s, "monitor"); err != nil {
		return err
	}
	fresh, claimed := ask.StallThresholds(flagFresh, flagClaimed)
	var errs []error
	for _, link := range s.Runs {
		if err := checkSprintWorker(cmd, board, s, link, now, fresh, claimed); err != nil {
			errs = append(errs, fmt.Errorf("%s#%d: %w", link.Repo, link.ID, err))
		}
	}
	return errors.Join(errs...)
}

func checkSprintWorker(cmd *cobra.Command, board string, s *weaveStory, link sprintRun, now time.Time, fresh, claimed time.Duration) error {
	dir, err := weaveQueueDirForSprintRun(link)
	if err != nil {
		return err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return err
	}
	run := findWeaveItem(q, link.ID)
	if run == nil || run.State != "working" || (!link.Born.IsZero() && !run.Created.Equal(link.Born)) || run.Register == "" && link.Story == "" {
		return nil
	}
	p, path, err := workerObservation(dir, run)
	if err != nil {
		return err
	}
	if old := link.Progress; old != nil {
		prior := *old
		prior.Rung = ""
		if prior == p {
			p.Rung = old.Rung
		}
	}
	last := p.Started
	if last.IsZero() {
		last = p.Born
	}
	threshold := fresh
	if !p.Output.IsZero() {
		threshold = claimed
		if p.Output.After(last) {
			last = p.Output
		}
	}
	if p.Workspace.After(last) {
		last = p.Workspace
	}
	var kind, body string
	if !last.IsZero() && now.Sub(last) >= threshold {
		switch p.Rung {
		case "":
			kind = "nudge"
			body = "Please report progress or the blocker holding this story."
			delivered, e := weaveSteerRun(dir, run, weaveConductorName(""), body, agentpty.SendSystemFrame)
			if e != nil {
				return e
			}
			if delivered {
				body += " Delivered live."
			} else {
				body += " Queued for resume."
			}
		case "nudge":
			kind = "step-in"
			body = workerFinding(run, path)
		case "step-in":
			target := link
			target.Born = p.Born
			target.Progress = &p
			ref := fmt.Sprintf("%s#%d", link.Repo, link.ID)
			err = sprintReassign(cmd, s.ID, ref, "", false, &target)
			if err != nil {
				body = "Steward: reassignment needs attention: " + err.Error()
				kind = "reassign"
			} else if len(sprintReassignChain(s, workerStoryID(link, run))) > 0 {
				kind = "reassign"
				body = "Steward: attempt limit reached; split the story."
			}
			// Successful dispatch already appended its own reassign entry.
			p.Rung = "reassign"
		}
	}
	if kind != "" {
		p.Rung = kind
	}
	if link.Progress != nil && *link.Progress == p && kind == "" {
		return nil
	}
	saveErr := withWeaveQueueLock(board, func(q *weaveQueue) error {
		card := findWeaveStory(q, s.ID)
		if card == nil {
			return fmt.Errorf("sprint disappeared")
		}
		if e := authorizeSprintLeaseToken(cmd, card, "monitor"); e != nil {
			return e
		}
		for i, r := range card.Runs {
			if r.Queue == link.Queue && r.Repo == link.Repo && r.ID == link.ID && r.Born.Equal(link.Born) {
				card.Runs[i].Progress = &p
				if kind != "" {
					weaveStoryAppend(card, weaveConductorName(""), kind, fmt.Sprintf("%s#%d %s", r.Repo, r.ID, body))
				}
				return nil
			}
		}
		return fmt.Errorf("sprint run unlinked during check")
	})
	return errors.Join(err, saveErr)
}

func workerStoryID(link sprintRun, run *weaveItem) string {
	if link.Story != "" {
		return link.Story
	}
	return run.Register
}
