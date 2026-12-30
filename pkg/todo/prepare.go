// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package todo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/issue"
)

// StoryDigest is the digest a prepare record keeps of the story's text: its
// title and body, whitespace at the ends ignored. Any other edit of the text
// changes it, which is how a ready story goes stale (Sprint 908).
func StoryDigest(it *issue.Issue) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(it.Title) + "\n" + strings.TrimSpace(it.Body)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ReadyStale reports whether a ready story's text changed after it was
// prepared — edited directly in its file or through a verb — so it needs
// another look before anyone is dispatched on it.
func ReadyStale(it *issue.Issue) bool {
	return it != nil && it.Status == StatusReady && it.PreparedDigest != StoryDigest(it)
}

// Unprepared reports whether a story has no current prepare record: it is
// still todo (or the issue register's open), or it is ready but stale. It is
// information by default; only a sprint that requires prepared stories
// refuses to dispatch one. Stories already in someone's hands, waiting on
// review, blocked or closed are not this check's business.
func Unprepared(it *issue.Issue) bool {
	if it == nil {
		return false
	}
	switch it.Status {
	case StatusTodo, issue.StatusOpen, "":
		return true
	}
	return ReadyStale(it)
}

// PrepareCommand is the command that writes the prepare record, quoted in
// every refusal so the agent that was refused can run it as written.
func PrepareCommand(id, repo string) string {
	cmd := "bashy todo prepare " + shortID(id)
	if strings.TrimSpace(repo) != "" {
		cmd = "bashy todo --base-dir " + repo + " prepare " + shortID(id)
	}
	return cmd
}

// Prepare marks a story ready and records who prepared it, when, and a digest
// of the text they prepared. Only todo, blocked and stale-or-current ready
// stories can be prepared: a story in someone's hands or under review is past
// preparation, and a closed one is finished.
func Prepare(st *issue.Store, ref, who string) (*issue.Issue, error) {
	it, err := ResolveRef(st, ref)
	if err != nil {
		return nil, err
	}
	switch it.Status {
	case StatusTodo, StatusReady, StatusBlocked, issue.StatusOpen, "":
	default:
		return nil, fmt.Errorf("story %s is %s — preparing is for a story not yet started (todo, blocked or ready); return it first with `bashy sprint yield` or `bashy todo status %s todo`", shortID(it.ID), it.Status, shortID(it.ID))
	}
	who = strings.TrimSpace(who)
	if record := bus.CurrentGatewayRecord(); record.Present() {
		if who != "" && (record.Owner == "" || who != record.Owner) {
			return nil, fmt.Errorf("todo prepare: --as names a different speaker")
		}
		who = record.String()
	} else if who == "" {
		who, _ = bus.ResolveAuthoredActor("")
	}
	if strings.TrimSpace(who) == "" {
		return nil, fmt.Errorf("todo prepare: no identity to record as the preparer — pass --as NAME from `bashy agent list`")
	}
	now := time.Now().UTC()
	it.Status = StatusReady
	it.PreparedBy = who
	it.Prepared = &now
	it.PreparedDigest = StoryDigest(it)
	if _, err := st.Save(it); err != nil {
		return nil, err
	}
	return it, nil
}

// staleOnEdit says that an edit changed the text of a prepared story, so its
// prepare record no longer matches. The edit changes nothing else: the status
// stays as it was, and only a sprint that requires prepared stories treats
// the story as not ready. Called by `todo edit` before the save.
func staleOnEdit(it *issue.Issue) string {
	if !ReadyStale(it) {
		return ""
	}
	return fmt.Sprintf("story %s was prepared before this edit and its text changed; status unchanged (%s) — `%s` records the new text as prepared", shortID(it.ID), it.Status, PrepareCommand(it.ID, ""))
}

func newPrepareCmd(sf storeFunc) *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:   "prepare <id|prefix>",
		Short: "mark a story ready: reviewed against what exists, triaged, sized and briefed",
		Long: `prepare is the one way a story becomes ready. Run it after the story text
says what remains: what already exists for the need, the triage result, the
priority, the size and the brief a worker starts from.

It records who prepared the story, when, and a digest of its text, shown by
todo show. Preparing is a tool, not a gate: by default a story is dispatched
whether or not it was prepared. A sprint that wants the gate turns it on with
  bashy sprint directive add <sprint> "prepared stories only" --by operator --preapprove require:prepared
and then sprint claim, assign, take, start and handoff take only ready
stories, until the directive is removed with bashy sprint directive rm.
Editing the text afterwards leaves the status alone and marks the record stale.`,
		Args:    cobra.ExactArgs(1),
		Example: "  bashy todo --repo prepare b279b83e\n  bashy todo --base-dir ~/src/yoke prepare b279b83e --as codex-gpt6.3-astra",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, _, err := sf()
			if err != nil {
				return err
			}
			it, err := Prepare(st, args[0], as)
			if err != nil {
				return err
			}
			recordStatusEvent(it)
			fmt.Fprintf(cmd.OutOrStdout(), "ready %s — %s (prepared by %s at %s)\n",
				shortID(it.ID), it.Title, it.PreparedBy, it.Prepared.Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "who prepared the story (default: this session's agent)")
	return cmd
}

// RequeueStatus is the status a story takes when it goes back to the queue
// unchanged (yielded, or its run ended without closing it): ready while its
// prepare record still matches the text, so preparing is not repeated for
// nothing; todo otherwise.
func RequeueStatus(it *issue.Issue) string {
	if it != nil && it.Prepared != nil && it.PreparedDigest != "" && it.PreparedDigest == StoryDigest(it) {
		return StatusReady
	}
	return StatusTodo
}
