package ask

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/policy/audit"
)

func approvalDecisionID(r Request, d Decision) string {
	return r.ID + "/" + d.At.UTC().Format(time.RFC3339Nano)
}

func approvalQuestion(r Request) (string, []decision.Option) {
	a := r.Approval
	argv, _ := audit.Redact(a.Argv)
	var options []decision.Option
	for _, o := range a.Options {
		options = append(options, decision.Option{ID: o.ID, Label: o.Name, Kind: o.Kind})
	}
	if len(options) == 0 {
		options = []decision.Option{{ID: VerdictAllow}, {ID: VerdictDeny}}
	}
	question := r.Prompt
	if question == "" {
		question = "Allow " + strings.Join(argv, " ") + "?"
	}
	return question, options
}

func approvalRecord(r Request, d Decision, opt DecideOpts, prior string) decision.Record {
	a := r.Approval
	argv, _ := audit.Redact(a.Argv)
	question, options := approvalQuestion(r)
	person := d.OnBehalfOf == "" && (opt.Caller.Human != "" || d.Via == ViaBoard || d.Via == ViaRemote || ((d.Via == ViaHuman || d.Via == ViaChat) && callerAgent() == ""))
	who := decision.Decider{ID: d.By, Version: d.DeciderVersion, OnBehalfOf: d.OnBehalfOf, Kind: "agent"}
	switch {
	case person:
		who.Kind = "person"
	case d.Via == ViaReview:
		who.Kind = "model"
	case d.Via == ViaPrecedent:
		who.Kind = "rule"
	case d.Via == ViaTimeout:
		who.Kind = "rule"
		who.Version = "ask-timeout-v1"
	}
	authority := "approval:" + r.ID
	if person {
		authority = "owner"
	}
	if d.OnBehalfOf != "" {
		authority = "delegated by " + d.OnBehalfOf
		if d.Instruction != "" {
			authority = "on the instruction of " + d.OnBehalfOf + ": " + d.Instruction
		}
	}
	replay := map[string]any{"verdict": d.Verdict, "source": a.Source, "mode": a.Mode, "always": d.Always, "need": a.Need}
	if d.ProposedBy != "" {
		replay["proposed_by"] = d.ProposedBy
	}
	return decision.Record{
		ID:        d.RecordID,
		At:        d.At.UTC(),
		Kind:      decision.Approval,
		Question:  question,
		Options:   options,
		Choice:    firstNonEmpty(d.OptionID, d.Verdict),
		Reason:    d.Reason,
		Decider:   who,
		Via:       d.Via,
		Authority: authority,
		Actor:     audit.Actor{Human: r.Requester.Principal, PID: r.Requester.PID, Agent: r.Requester.Tool, Session: a.Session},
		Labelled:  person,
		Links:     decision.Links{ApprovalID: r.ID, TraceID: firstNonEmpty(opt.TraceID, r.ID)},
		Subject:   decision.Subject{Argv: argv, Effects: a.Effects, Token: a.Token, Cwd: r.Requester.Cwd},
		Scope:     decision.Scope{Session: a.Session, Sprint: a.Sprint},
		Replay:    replay,
		Ref:       firstNonEmpty(prior, d.Precedent),
		Reverses:  prior != "",
	}
}

// The CAS publishes the decision and its pending journal row together. If
// archiving fails, retry or expiry can finish it without recreating who answered.
type storedDecision struct {
	Decision
	Journal *decision.Record `json:"journal,omitempty"`
}

func publishApprovalRow(dir string, row decision.Record, recovery bool) error {
	lock, err := lockfile.Acquire(filepath.Join(dir, "journal.lock"), lockfile.Holder{Intent: "archive approval"})
	if err != nil {
		return err
	}
	defer lock.Release()
	marker := filepath.Join(dir, fmt.Sprintf("archived-%d", row.At.UnixNano()))
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	found := false
	if recovery {
		// A crash can separate the append from its marker. Scan only on repair.
		found, err = alreadyArchived(row.ID)
		if err != nil {
			return err
		}
	}
	if !found {
		if err := decision.Append(row); err != nil {
			return fmt.Errorf("ask: settled approval pending local archive: %w", err)
		}
	}
	if err := learnApprovalRule(row); err != nil {
		return err
	}
	return os.WriteFile(marker, nil, 0600)
}

func alreadyArchived(id string) (bool, error) {
	path, err := decision.Path()
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	for {
		var entry struct {
			ID string `json:"id"`
		}
		line, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if json.Unmarshal(line, &entry) == nil && entry.ID == id {
			return true, nil
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
	}
}

// Retention never discards the only surviving copy of an pending journal write.
func repairApprovalRows(dir string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "decision*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var stored storedDecision
		if err = json.Unmarshal(data, &stored); err != nil {
			return err
		}
		if stored.Journal != nil {
			if err = publishApprovalRow(dir, *stored.Journal, true); err != nil {
				return err
			}
		}
	}
	return nil
}
