package weave

// VOLUNTEERING FOR A STORY — claim, submit, yield.
//
// A sprint's stories were reachable (`sprint next`) and closable (`todo done`),
// but there was no way for an agent to say I AM WORKING ON THIS. Two agents
// could pick the same p0 off the same board and discover the collision in a
// merge conflict, and the manager learned who was doing what only by asking.
//
// Three verbs, and the pairing matters:
//
//	claim    I am taking this story        (exclusive; announces to the manager)
//	yield    I am giving it back unfinished (the honest inverse of claim)
//	submit   it is ready for review/merge   (hands the decision to the manager)
//	accept   the manager verified it        (the only sprint-story close path)
//
// `claim`/`yield` is the pair. `submit` is not its opposite — it is the
// transition OUT of the pair, into the manager's hands. Conflating submit with
// yield would lose exactly the distinction that matters to whoever is watching
// the board: work handed back is available, work submitted is not.
//
// # Why the manager is notified rather than expected to look
//
// The sprint manager cannot poll every story of every sprint it holds. A claim
// is the moment the manager's picture of the sprint changes, so the claim
// publishes it — to the manager's inbox, addressed by name, on the sprint's own
// topic and room. That is the same bus the sprint's reachability check already
// measures, so an unread claim shows up as an unanswered message and blocks the
// manager from handing off over it.
//
// # Why a claim is not a lock
//
// It is an exclusive ANNOUNCEMENT, not a mutex: it stops two agents starting
// the same story by accident, and it is deliberately steal-able by an operator
// (--force) because the alternative — work permanently pinned to an agent that
// died — is the worse failure. The real isolation is the weave workspace.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// storyKind is the coord kind of a story claim: an announce-mode record, with
// no TTL, so a claim shows in `bashy claim list` for as long as the story is
// held. The todo Assignee stays the visible record; the claim mirrors it.
const storyKind = "story"

func init() {
	coord.RegisterKind(coord.Kind{
		Name: storyKind, Match: coord.MatchName, Modes: []string{coord.ModeAnnounce},
	})
}

func storyClaimRef(sprint int64, storyID string) coord.Ref {
	return coord.Ref{Kind: storyKind, Name: fmt.Sprintf("%d/%s", sprint, storyID)}
}

// recordStoryClaim mirrors a claim the todo gate already admitted into the
// ledger. Force is set because the Assignee check has decided who may hold the
// story: a leftover record for anyone else is an orphan, not a competitor.
func recordStoryClaim(sprint int64, storyID, who, intent string) error {
	_, err := coord.AcquireRef(context.Background(), coord.Request{
		Ref: storyClaimRef(sprint, storyID), Holder: principal.Ref{Name: who},
		Intent: intent, Mode: coord.ModeAnnounce, Force: true,
	})
	return err
}

// preflightStoryClaimLedger runs before a claim/yield/submit changes the story:
// the todo assignment and the claim ledger are two stores, and a ledger the
// session may not write (a sandbox denial, not contention) must fail the command
// while both still agree — not after the assignment already moved.
func preflightStoryClaimLedger() error {
	return coord.Preflight()
}

// releaseStoryClaim drops who's claim; the caller has already proven who holds
// the story, so a record for another holder is left alone and reported.
func releaseStoryClaim(sprint int64, storyID, who string) error {
	ref := storyClaimRef(sprint, storyID)
	err := coord.ReleaseRef(context.Background(), ref, principal.Ref{Name: who}, 0)
	var conflict *coord.Conflict
	if errors.As(err, &conflict) && conflict.Claim != nil && strings.EqualFold(conflict.Claim.Holder.Name, who) {
		_, rerr := coord.ReclaimClaims(coord.DefaultDir(), func(c *coord.Claim) (string, bool) {
			return "sprint story transition", c.Kind == ref.Kind && c.Resource == ref.Name && strings.EqualFold(c.Holder.Name, who)
		})
		return rerr
	}
	return err
}

// notifySprintOwner tells the manager that its picture of the sprint changed.
//
// Unlike pingSprintConductor this does NOT require a held lease: a story can be
// claimed while the seat is empty, and that is precisely when the manager most
// needs the message waiting when it arrives. Delivery failure is returned but
// never fatal to the claim — the durable record is the story itself, and losing
// a notification must not lose the work.
func notifySprintOwner(s *weaveStory, from, body string) error {
	owner := strings.TrimSpace(s.Owner)
	if owner == "" || owner == from {
		return nil
	}
	n := bus.Notification{
		Principal: from,
		Topic:     sprintTopic(s.ID),
		To:        owner,
		Body:      body,
		Priority:  bus.DeliveryQueued,
	}
	if s.Contact != nil {
		n.Room = s.Contact.Ref
	}
	return bus.Publish(n)
}

// resolveSprintStoryFor finds a story in one of the sprint's tracked roots.
func resolveSprintStoryFor(s *weaveStory, repo, ref string) (string, *issue.Issue, error) {
	roots := sprintDeclaredStoryRoots(s)
	if strings.TrimSpace(repo) != "" {
		root, err := normalizeStoryRoot(repo)
		if err != nil {
			return "", nil, err
		}
		roots = []string{root}
	}
	if len(roots) == 0 {
		if root, err := normalizeStoryRoot(""); err == nil {
			roots = []string{root}
		}
	}
	for _, root := range roots {
		it, err := todopkg.ResolveRef(todopkg.RepoStore(root), ref)
		if err == nil && it != nil {
			if !storyBelongsToSprint(it, s) {
				return "", nil, fmt.Errorf("story %s belongs to sprint #%d, not #%d", it.ID, it.Sprint, s.ID)
			}
			return root, it, nil
		}
	}
	return "", nil, fmt.Errorf("story %q not found in any root tracked by sprint #%d", ref, s.ID)
}

func newSprintClaimCmd() *cobra.Command {
	var flags weaveOutputFlags
	var owner, repo, unprepared string
	var force bool
	cmd := &cobra.Command{
		Use:     "claim <sprint> <story>",
		Aliases: []string{"take-story"},
		Short:   "Volunteer for a story on an active sprint — announces it to the manager",
		Long: `claim is how an agent volunteers. It marks the story as yours, and tells
the sprint's manager, so two agents cannot start the same p0 and discover it in
a merge conflict.

The claimant must be a live entry in "bashy agent" for the same reason a sprint
owner must: the manager will reply to this name, and a name nobody is behind
turns a collaboration into a wait.

A claim is an exclusive ANNOUNCEMENT, not a lock. --force takes a story held by
somebody else, because work pinned forever to an agent that died is worse than a
contested claim. The real isolation is the weave workspace.

Finish with submit (ready for review) or yield (handing it back unfinished).`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint claim", args[0])
			if err != nil {
				return err
			}
			return runSprintStoryClaim(cmd, id, args[1], owner, repo, force, &flags, unprepared)
		},
	}
	attachUnpreparedOverride(cmd, &unprepared)
	role.AttachOwner(cmd.Flags(), &owner, role.Assignee,
		"agent claiming the story (default $WEAVE_AGENT/$WEAVE_CONDUCTOR)")
	cmd.Flags().StringVar(&owner, "as", "", "alias for --owner")
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	cmd.Flags().BoolVar(&force, "force", false, "take a story another agent holds")
	flags.attach(cmd)
	return cmd
}

func runSprintStoryClaim(cmd *cobra.Command, id int64, ref, as, repo string, force bool, flags *weaveOutputFlags, unprepared ...string) error {
	override := strings.Join(unprepared, " ")
	who := strings.TrimSpace(as)
	if who == "" {
		who = weaveConductorName("")
	}
	if err := validateSprintClaimant(who); err != nil {
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint claim", weavecli.ExitPrecondFail, err))
	}
	who, _ = canonicalFleetAgentName(who)
	return runWeaveStoryMutate(cmd, id, "sprint claim", flags, func(s *weaveStory) (string, error) {
		if !sprintColumnOpen(s.Column) {
			return "", fmt.Errorf("sprint #%d is %s — only an ACTIVE sprint takes volunteers", id, s.Column)
		}
		root, it, err := resolveSprintStoryFor(s, repo, ref)
		if err != nil {
			return "", err
		}
		if err := sprintStoryReadyError("sprint claim", s, root, it, override); err != nil {
			return "", err
		}
		if todopkg.Unprepared(it) {
			recordUnpreparedOverride(s, who, "sprint claim", "story "+shortSprintStoryID(it.ID), override)
		}
		if personalDispatchFor(cmd).matches(id, it.ID, who) {
			return claimAuthorizedStory(s, id, todopkg.RepoStore(root), it, who, force)
		}
		return claimSprintStory(s, id, root, it, who, force)
	})
}

// A remote worker has an authenticated lease receipt instead of a local
// catalog entry. Both paths use the same assignment and claim ledger.
func claimSprintStory(s *weaveStory, id int64, root string, it *issue.Issue, who string, force bool) (string, error) {
	return claimSprintStoryInStore(s, id, todopkg.RepoStore(root), it, who, force)
}

func claimSprintStoryInStore(s *weaveStory, id int64, store *issue.Store, it *issue.Issue, who string, force bool) (string, error) {
	if err := checkDeliveryMandate(id, it.ID, who, "claim"); err != nil {
		return "", err
	}
	return claimAuthorizedStory(s, id, store, it, who, force)
}

func claimAuthorizedStory(s *weaveStory, id int64, store *issue.Store, it *issue.Issue, who string, force bool) (string, error) {
	if err := checkContractStory(s, it, who, true); err != nil {
		return "", err
	}
	if todopkg.IsClosed(it.Status) {
		return "", fmt.Errorf("story %s is already closed", it.ID)
	}
	if held := strings.TrimSpace(it.Assignee); held != "" && !strings.EqualFold(held, who) && !storyHolderCloneOf(held, who) && !force {
		return "", fmt.Errorf("story %s is held by %s — coordinate with them (`bashy mb send %s ...`), or --force to take it",
			it.ID, held, held)
	}
	if err := preflightStoryClaimLedger(); err != nil {
		return "", err
	}
	prev := strings.TrimSpace(it.Assignee)
	it.Assignee = who
	it.Status = todopkg.StatusAssigned
	if _, err := store.Save(it); err != nil {
		return "", fmt.Errorf("record the claim: %w", err)
	}
	note := fmt.Sprintf("%s claimed story %s — %s", who, shortSprintStoryID(it.ID), it.Title)
	if prev != "" && !strings.EqualFold(prev, who) {
		note = fmt.Sprintf("%s TOOK story %s from %s — %s", who, shortSprintStoryID(it.ID), prev, it.Title)
	}
	weaveStoryAppend(s, who, "system", note)
	emitSprintEvent(context.Background(), id, it.ID, sprintActionClaim,
		sprintEventSeats{conductor: s.Owner, worker: who}, "")
	delivery := ""
	if err := recordStoryClaim(id, it.ID, who, it.Title); err != nil {
		delivery = fmt.Sprintf("; claim ledger NOT updated (%v)", err)
	}
	if err := notifySprintOwner(s, who, note+" (sprint #"+strconv.FormatInt(id, 10)+")"); err != nil {
		// Reported, never swallowed: a manager that was not told is a
		// manager that will be surprised, and silence here reads exactly
		// like a delivered message.
		delivery += fmt.Sprintf("; manager NOT notified (%v) — tell %s yourself", err, s.Owner)
	}
	return fmt.Sprintf("sprint #%d: %s claimed %s — submit when ready, yield to hand it back%s",
		id, who, shortSprintStoryID(it.ID), delivery), nil
}

func newSprintYieldCmd() *cobra.Command {
	var flags weaveOutputFlags
	var as, repo, reason string
	cmd := &cobra.Command{
		Use:     "yield <sprint> <story>",
		Aliases: []string{"untake-story", "unclaim"},
		Short:   "Give a claimed story back to the sprint, unfinished",
		Long: `yield is the honest inverse of claim: this story is not finished and I am
not the one finishing it. The story returns to the open queue, and the manager
is told, so it stops counting on work nobody is doing.

It is deliberately NOT the same as submit. Yielded work is available for
somebody else; submitted work is waiting on the manager. Collapsing the two
would hide which of those a story is in — the one thing anybody scanning the
board needs to know.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			return runSprintStoryYield(cmd, id, args[1], as, repo, reason, &flags)
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "yielding agent (default $WEAVE_AGENT/$WEAVE_CONDUCTOR)")
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	cmd.Flags().StringVarP(&reason, "message", "m", "", "why it is being handed back — what the next agent should know")
	flags.attach(cmd)
	return cmd
}

func runSprintStoryYield(cmd *cobra.Command, id int64, ref, as, repo, reason string, flags *weaveOutputFlags) error {
	who := strings.TrimSpace(as)
	if who == "" {
		who = weaveConductorName("")
	}
	return runWeaveStoryMutate(cmd, id, "sprint yield", flags, func(s *weaveStory) (string, error) {
		root, it, err := resolveSprintStoryFor(s, repo, ref)
		if err != nil {
			return "", err
		}
		held := strings.TrimSpace(it.Assignee)
		if held == "" {
			return "", fmt.Errorf("story %s is not claimed by anyone", it.ID)
		}
		if !strings.EqualFold(held, who) {
			return "", fmt.Errorf("story %s is held by %s, not %s — only the holder can yield it", it.ID, held, who)
		}
		if err := preflightStoryClaimLedger(); err != nil {
			return "", err
		}
		it.Assignee = ""
		it.Status = todopkg.RequeueStatus(it)
		if _, err := todopkg.RepoStore(root).Save(it); err != nil {
			return "", fmt.Errorf("record the yield: %w", err)
		}
		delivery := ""
		if err := releaseStoryClaim(id, it.ID, who); err != nil {
			delivery = fmt.Sprintf("; claim ledger NOT released (%v)", err)
		}
		note := fmt.Sprintf("%s yielded story %s back to the queue", who, shortSprintStoryID(it.ID))
		if r := strings.TrimSpace(reason); r != "" {
			note += ": " + r
		}
		weaveStoryAppend(s, who, "decision", note)
		if err := notifySprintOwner(s, who, note+" (sprint #"+strconv.FormatInt(id, 10)+")"); err != nil {
			delivery += fmt.Sprintf("; manager NOT notified (%v)", err)
		}
		return fmt.Sprintf("sprint #%d: %s yielded %s — it is open again%s",
			id, who, shortSprintStoryID(it.ID), delivery), nil
	})
}

func newSprintSubmitCmd() *cobra.Command {
	var flags weaveOutputFlags
	var as, repo, evidence string
	cmd := &cobra.Command{
		Use:   "submit <sprint> <story>",
		Short: "Hand a finished story to the manager for merge or closure",
		Long: `submit says the work is done and the decision is now the manager's.

Include verification evidence with -m so the manager can review the delivery.

The story stays assigned to you until the manager closes it. That is
deliberate: work waiting on manager action is not available for somebody else to pick
up, and pretending otherwise is how two agents end up on one story.`,
		Args:    cobra.ExactArgs(2),
		Example: "  bashy sprint submit 99 3ceb3afc -m \"coreutils 9fa9f08; go test ./pkg/weave green\"",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			return runSprintStorySubmit(cmd, id, args[1], as, repo, evidence, &flags)
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "submitting agent (default $WEAVE_AGENT/$WEAVE_CONDUCTOR)")
	cmd.Flags().StringVar(&as, "owner", "", "alias for --as")
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	cmd.Flags().StringVarP(&evidence, "message", "m", "", "verification evidence for the manager")
	cmd.Flags().String("commit", "", "the candidate commit this submission delivers, REPO@SHA or SHA: a review verdict naming it counts even when recorded before the submission")
	flags.attach(cmd)
	return cmd
}

const kindSubmit = "submit"

func runSprintStorySubmit(cmd *cobra.Command, id int64, ref, as, repo, evidence string, flags *weaveOutputFlags) error {
	who := strings.TrimSpace(as)
	if who == "" {
		who = weaveConductorName("")
	}
	var reviewer, reviewNote string
	var last bool
	var pending storySave
	err := runWeaveStoryMutate(cmd, id, "sprint submit", flags, func(s *weaveStory) (string, error) {
		root, it, err := resolveSprintStoryFor(s, repo, ref)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(as) == "" {
			held := strings.TrimSpace(it.Assignee)
			if held != "" {
				who = held
			}
		}
		if err := checkContractStory(s, it, who, true); err != nil {
			return "", err
		}
		if held := strings.TrimSpace(it.Assignee); held != "" && !strings.EqualFold(held, who) {
			return "", fmt.Errorf("story %s is held by %s, not %s — claim it first, or let them submit it", it.ID, held, who)
		}
		if strings.TrimSpace(it.Assignee) == "" {
			return "", errors.New(unclaimedSubmitHint(id, it.ID, who))
		}
		message := strings.TrimSpace(evidence)
		if message == "" || strings.HasSuffix(strings.ToLower(message), "verify:") {
			return "", errors.New("sprint submit requires verification evidence (-m)")
		}
		if err := preflightStoryClaimLedger(); err != nil {
			return "", err
		}
		// The story itself says it waits on the manager (Sprint 908), so the
		// board reads it from state. The write waits until the card commits,
		// and a replayed submit below still carries it, so a retry repairs a
		// story whose save failed after the card had recorded the delivery.
		if !todopkg.IsClosed(it.Status) && it.Status != todopkg.StatusSubmitted {
			now := time.Now().UTC()
			it.Status, it.SubmittedBy, it.Submitted = todopkg.StatusSubmitted, who, &now
			pending = storySave{root: root, it: it}
		}
		note := fmt.Sprintf("%s submitted story %s for merge/closure", who, shortSprintStoryID(it.ID))
		evidenceRef := strings.TrimSpace(evidence)
		if evidenceRef != "" {
			note += ": " + evidenceRef
		}
		commit, _ := cmd.Flags().GetString("commit")
		commit = strings.TrimSpace(commit)
		// The terminal wrapper may replay after a crash. Only deduplicate
		// matching evidence for the same revision. A new candidate must
		// reach the thread so acceptance checks its own review.
		for i := len(s.Thread) - 1; i >= 0; i-- {
			c := s.Thread[i]
			if c.storyDeliveryBoundary(shortSprintStoryID(it.ID)) {
				break
			}
			// A rollback (A, B, A) is a new submission, even if its note
			// matches the first delivery.
			if !c.submitsStory(it.ID) {
				continue
			}
			if c.Commit != commit {
				break
			}
			if c.Body == note && c.Author == who {
				return "delivery already submitted", nil
			}
		}
		if commit == "" && strings.HasPrefix(evidence, "weave worker Story-ID: ") {
			// A worker may explicitly submit before its wrapper exits. Do not
			// submit twice in the same claim lifecycle. A later claim/yield
			// starts a new lifecycle and permits a new delivery.
			for i := len(s.Thread) - 1; i >= 0; i-- {
				c := s.Thread[i]
				if c.storyDeliveryBoundary(shortSprintStoryID(it.ID)) {
					break
				}
				if c.Author == who && c.submitsStory(it.ID) {
					return "worker already submitted this claim", nil
				}
			}
		}
		weaveStoryAppendEntry(s, weaveComment{
			Author: who, Kind: kindSubmit, Body: note, StoryID: it.ID, EvidenceRef: evidenceRef,
			Commit: commit,
		})
		emitSprintEvent(cmd.Context(), id, it.ID, sprintActionSubmit,
			sprintEventSeats{conductor: s.Owner, worker: who, reviewer: s.Reviewer}, "")
		delivery := ""
		if err := releaseStoryClaim(id, it.ID, who); err != nil {
			delivery = fmt.Sprintf("; claim ledger NOT released (%v)", err)
		}
		if err := notifySprintOwner(s, who, note+" (sprint #"+strconv.FormatInt(id, 10)+")"); err != nil {
			delivery += fmt.Sprintf("; manager NOT notified (%v) — tell %s yourself", err, s.Owner)
		}
		last = !hasPendingStory(s, who)
		reviewer = s.Reviewer
		reviewNote = fmt.Sprintf("sprint #%d: %s submitted %s. Review the evidence and record your verdict with bashy sprint review-result %d --story %s --verdict approve (or --verdict request-changes)", id, who, it.ID, id, it.ID)
		owner := s.Owner
		if owner == "" {
			owner = "the manager"
		}
		return fmt.Sprintf("sprint #%d: %s submitted %s — %s can merge or close it%s",
			id, who, shortSprintStoryID(it.ID), owner, delivery), nil
	})
	if err != nil {
		return err
	}
	if err := pending.apply("submit", id); err != nil {
		return err
	}
	if last {
		releaseSprintRepo(cmd)
	}
	wakeSprintReviewer(cmd, id, who, reviewer, reviewNote)
	return nil
}

func newSprintAcceptCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repo, evidence string
	cmd := &cobra.Command{
		Use:   "accept <sprint> <story>",
		Short: "Close a story: a submitted one, or one the manager did or nobody claimed",
		Long: `For contracted work the budget owner accepts a submitted delivery with
-m describing the owner checks. Otherwise accept closes a story: the manager records the decision on the card and the
story becomes done. Evidence comes from the submission, or from -m. A story
nobody claimed is taken and closed by the manager in this one command; a story
someone else holds needs their submission first (bashy sprint submit).

No review is required by default. To require an approving review from another
vendor before accept on this sprint, turn it on:
  bashy sprint directive add <sprint> "reviews on this sprint" --by operator --preapprove require:review
and turn it off again with ` + "`bashy sprint directive rm <sprint> <directive>`" + `. A sprint
with a designated reviewer (sprint handoff --reviewer) requires it too. Where
it is required, --override --reason "<why>" accepts one story without it and
records the reason on the card.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("sprint must be an integer: %q", args[0])
			}
			return runSprintStoryAccept(cmd, id, args[1], repo, evidence, &flags)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	cmd.Flags().StringVarP(&evidence, "message", "m", "", "evidence or manager note recorded with the acceptance")
	sprintLadderFlags(cmd)
	cmd.Flags().Int("rework", 0, "number of rework rounds")
	cmd.Flags().Bool("no-rating", false, "accept without a ladder event")
	flags.attach(cmd)
	return cmd
}

func (c weaveComment) submitsStory(storyID string) bool {
	if c.Kind == kindSubmit {
		return c.StoryID == storyID
	}
	// Older submissions only recorded the short story ID in the body.
	return (c.Kind == "decision" || c.Kind == "") && strings.Contains(c.Body, " submitted story "+shortSprintStoryID(storyID)+" for ")
}

func sprintSubmissionEvidence(s *weaveStory, storyID string) bool {
	short := shortSprintStoryID(storyID)
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.storyDeliveryBoundary(short) {
			return false
		}
		if c.submitsStory(storyID) {
			return true
		}
	}
	return false
}

// A rejected delivery cannot satisfy a later accept or suppress a resubmit
// with identical evidence. Claim, yield and reject start a new review round.
func (c weaveComment) storyDeliveryBoundary(short string) bool {
	// Instructions can quote lifecycle messages. Only events from the
	// claim, yield and rejection writers start a new delivery round.
	if c.Kind != kindSystem && c.Kind != "decision" && c.Kind != "" {
		return false
	}
	for _, marker := range []string{" claimed story ", " TOOK story ", " yielded story ", " rejected story "} {
		if strings.Contains(c.Body, marker+short) {
			return true
		}
	}
	return false
}

func sprintAcceptanceEvidence(s *weaveStory, storyID string) bool {
	needle := " accepted story " + shortSprintStoryID(storyID)
	for _, c := range s.Thread {
		if (c.Kind == "decision" || c.Kind == "") && strings.Contains(c.Body, needle) {
			return true
		}
	}
	return false
}

func runSprintStoryAccept(cmd *cobra.Command, id int64, ref, repo, evidence string, flags *weaveOutputFlags) error {
	var event *ladder.Event
	var ratingErr error
	var acceptedRoot, acceptedStoryID, acceptedSprintUUID, acceptedActor string
	var acceptedStoryWeave int64
	var acceptedMaxEpochs map[string]uint64
	var pending storySave
	skip, _ := cmd.Flags().GetBool("no-rating")
	overrideReason := sprintOverrideReason(cmd)
	rework, _ := cmd.Flags().GetInt("rework")
	if rework < 0 {
		return fmt.Errorf("--rework must be non-negative")
	}
	err := runWeaveStoryMutate(cmd, id, "sprint accept", flags, func(s *weaveStory) (string, error) {
		var actor string
		if contracted(s) {
			if err := requireBudgetOwner(s, "sprint accept"); err != nil {
				return "", err
			}
			actor = budgetOwner(s)
		} else {
			if err := requireSprintManager(s); err != nil {
				return "", err
			}
			actor = s.Lease.Holder
		}
		root, it, err := resolveSprintStoryFor(s, repo, ref)
		if err != nil {
			return "", err
		}
		if contracted(s) {
			if err := requireMergedDelivery(s.Budget, it.ID); err != nil {
				return "", err
			}
		}
		// Accept implies claim: a story nobody claimed is the manager's own to
		// close, in this one command. A story someone else holds still needs
		// their submission.
		held := strings.TrimSpace(it.Assignee)
		repositoryDelivery := contracted(s) && s.Budget.Onboarding != nil && s.Budget.Onboarding.Repository != ""
		if contracted(s) {
			if err := checkContractStory(s, it, held, false); err != nil {
				return "", err
			}
			if repositoryDelivery {
				last, ok, err := latestDelivery(s.Budget, it.ID)
				if err != nil || !ok || (last.SeenAt.After(s.Budget.Onboarding.Deadline) && last.LateReason == "") || strings.EqualFold(actor, held) {
					return "", fmt.Errorf("the winning contractor's PR must be observed by the deadline; run paid-work job check %d %s --pr N", id, it.ID)
				}
			} else if strings.EqualFold(actor, held) || it.Status != todopkg.StatusSubmitted || !strings.EqualFold(it.SubmittedBy, held) || it.Submitted == nil || it.Submitted.After(s.Budget.Onboarding.Deadline) {
				return "", fmt.Errorf("the winning contractor must submit by the deadline; check bashy sprint budget show %d", id)
			}
			if err := s.Budget.Onboarding.verifyMembers(cmd.Context()); err != nil {
				return "", err
			}
			if strings.TrimSpace(evidence) == "" {
				return "", fmt.Errorf("owner approval needs a verdict; run bashy sprint accept %d %s -m OWNER_CHECKS", id, it.ID)
			}
		}
		claimedHere := held == ""
		if claimedHere {
			held = actor
		}
		if !repositoryDelivery && !sprintSubmissionEvidence(s, it.ID) && !strings.EqualFold(held, actor) {
			return "", fmt.Errorf("story %s has no submitted delivery evidence — run `bashy sprint submit %d %s -m \"<evidence>\"` first", it.ID, id, it.ID)
		}
		if todopkg.IsClosed(it.Status) {
			return "", fmt.Errorf("story %s is already closed", it.ID)
		}
		if undisposed := storyUndisposedRuns(s, root, it.ID, it.Weave); len(undisposed) > 0 {
			return "", fmt.Errorf("story %s cannot be accepted — %d linked run(s) still hold unsettled work:\n  %s",
				shortSprintStoryID(it.ID), len(undisposed), strings.Join(undisposed, "\n  "))
		}
		if err := preflightAttachedStoryClaims(s, id, it.ID, false); err != nil {
			return "", fmt.Errorf("story %s cannot be accepted — %w", shortSprintStoryID(it.ID), err)
		}
		if err := preflightStoryClaimLedger(); err != nil {
			return "", err
		}
		acceptedMaxEpochs = snapshotMatchingClaimEpochs(s, id, it.ID, false)
		remoteBinding, err := circleAcceptance(cmd, s.PoolLease, it.ID, held, evidence, skip)
		if err != nil {
			return "", err
		}
		// A review is opt-in (sprintReviewRequired): the tool checks for one
		// only on a sprint that asked for it. Where it is on and the outcome
		// is a fact (a test result, a ruling) the owner may waive it for a
		// story by a directive; the waiver is named on the acceptance so the
		// card shows why no reviewer approved.
		// An operator override with a reason (--override --reason TEXT) passes
		// it once, and the reason is recorded on the acceptance.
		var waiver SprintDirective
		waived, overridden := false, false
		if sprintReviewRequired(s) {
			if waiver, waived = sprintReviewWaiver(s, it.ID); !waived {
				if err := requireSprintReviewer(s, it.ID, held, remoteBinding); err != nil {
					if overrideReason == "" {
						return "", fmt.Errorf("%w; or waive it for this story: bashy sprint directive add %d \"<the owner's reason>\" --by operator --preapprove no-review:%s; or accept it once without one: bashy sprint accept %d %s --override --reason \"<why>\"; or stop requiring reviews on this sprint: %s", err, id, shortSprintStoryID(it.ID), id, it.ID, sprintRequirementOff(s, sprintCheckReview))
					}
					overridden = true
				}
			}
		}
		// The done write waits until the card commits (Sprint 908 review):
		// a card that fails to record the acceptance leaves the story as it
		// was, never done on its own.
		if claimedHere {
			it.Assignee = actor
		}
		it.Status = todopkg.StatusDone
		now := time.Now().UTC()
		if repositoryDelivery {
			previous, found, err := latestDelivery(s.Budget, it.ID)
			if err != nil {
				return "", err
			}
			if found && previous.State == "accepted" {
				now = previous.AcceptedAt
			}
		}
		it.Closed = &now
		it.ClosedBy = actor
		if contracted(s) {
			if s.Budget.Accepted == nil {
				s.Budget.Accepted = make(map[string]time.Time)
			}
			s.Budget.Accepted[it.ID] = now
			if err := appendDeliveryAccepted(s.Budget, it.ID, now); err != nil {
				return "", err
			}
		}
		pending = storySave{root: root, it: it}
		acceptedRoot = root
		acceptedStoryID = it.ID
		acceptedSprintUUID = s.UUID
		acceptedActor = actor
		acceptedStoryWeave = it.Weave
		note := fmt.Sprintf("%s accepted story %s", actor, shortSprintStoryID(it.ID))
		if message := strings.TrimSpace(evidence); message != "" {
			note += ": " + message
		}
		if claimedHere {
			note += " (unclaimed until now; the manager took and closed it)"
		}
		if waived {
			note += fmt.Sprintf(" (review waived by %s, directive %s: %s)", waiver.By, sprintDirectiveDisplayID(waiver.ID), waiver.Text)
		}
		if overridden {
			note += fmt.Sprintf(" (required review overridden: %s)", overrideReason)
		}
		weaveStoryAppend(s, actor, "decision", note)
		emitSprintEvent(cmd.Context(), id, it.ID, sprintActionAccept,
			sprintEventSeats{conductor: actor, worker: held, reviewer: s.Reviewer}, "success")
		if !skip {
			event, ratingErr = sprintLadderDelivery(cmd, s, it, actor, root, now)
		}
		return fmt.Sprintf("sprint #%d: accepted story %s", id, shortSprintStoryID(it.ID)), nil
	})
	if err != nil {
		return err
	}
	if err := pending.apply("accept", id); err != nil {
		return err
	}
	if acceptedStoryID != "" {
		acts, rerr := reclaimStoryResources(storyReclaimOptions{
			SprintID:      id,
			SprintUUID:    acceptedSprintUUID,
			StoryRoot:     acceptedRoot,
			StoryID:       acceptedStoryID,
			StoryWeaveID:  acceptedStoryWeave,
			Actor:         acceptedActor,
			ClosingVerb:   "sprint accept",
			MaxEpochByKey: acceptedMaxEpochs,
		})
		if rerr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "sprint accept: claim reclaim warning: %v\n", rerr)
		}
		if _, failures := sprintReclaimSummary(acts); len(failures) > 0 {
			fmt.Fprintf(cmd.ErrOrStderr(), "sprint accept: cleanup warning: %s\n", strings.Join(failures, "; "))
		}
	}
	if skip {
		fmt.Fprintln(cmd.OutOrStdout(), "ladder: unrated by manager")
	} else if ratingErr != nil {
		fmt.Fprintf(cmd.OutOrStdout(), "ladder: not rated — %v\n", ratingErr)
	} else {
		sprintLadderAppend(cmd, event)
	}
	offerKBConfirmForSprintStory(cmd, acceptedRoot, pending.it, flags.mode())
	return nil
}

func offerKBConfirmForSprintStory(cmd *cobra.Command, repoRoot string, it *issue.Issue, mode weavecli.OutputMode) {
	if it == nil {
		return
	}
	in := cmd.InOrStdin()
	out := cmd.OutOrStdout()
	interactive := kb.IsInteractiveInput(in)
	if mode == weavecli.OutputJSON {
		out = cmd.ErrOrStderr()
		interactive = false
	}
	kb.OfferStoryConfirm(kb.StoryConfirmOptions{
		StoryID:     it.ID,
		Since:       it.Created,
		RepoDir:     repoRoot,
		Interactive: interactive,
		In:          in,
		Out:         out,
		Err:         cmd.ErrOrStderr(),
	})
}

// reject records a review decision without failing the worker's delivery or
// returning the story to the open queue. The story stays with its assignee.
func newSprintRejectCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repo, reason string
	cmd := &cobra.Command{
		Use:   "reject <sprint> <story>",
		Short: "Return a submitted story to doing with review feedback",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint reject", args[0])
			if err != nil {
				return err
			}
			return runSprintStoryReject(cmd, id, args[1], repo, reason, &flags)
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	cmd.Flags().StringVarP(&reason, "message", "m", "", "required review feedback")
	flags.attach(cmd)
	return cmd
}

func runSprintStoryReject(cmd *cobra.Command, id int64, ref, repo, reason string, flags *weaveOutputFlags) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("sprint reject requires -m REASON")
	}
	return runWeaveStoryMutate(cmd, id, "sprint reject", flags, func(s *weaveStory) (string, error) {
		actor := weaveStoryConductorName(s, "")
		if s.Lease == nil || !strings.EqualFold(strings.TrimSpace(s.Lease.Holder), actor) {
			return "", fmt.Errorf("only sprint #%d's current manager may reject stories", id)
		}
		root, it, err := resolveSprintStoryFor(s, repo, ref)
		if err != nil {
			return "", err
		}
		if todopkg.IsClosed(it.Status) {
			return "", fmt.Errorf("story %s is already closed", it.ID)
		}
		worker := strings.TrimSpace(it.Assignee)
		if worker == "" {
			return "", fmt.Errorf("story %s has no worker to return it to", it.ID)
		}
		if !sprintSubmissionEvidence(s, it.ID) {
			return "", fmt.Errorf("story %s has no submitted delivery to reject", it.ID)
		}
		if err := preflightStoryClaimLedger(); err != nil {
			return "", err
		}
		short := shortSprintStoryID(it.ID)
		note := fmt.Sprintf("%s rejected story %s: %s", actor, short, reason)
		// Store the same decision in the portable story and the host board.
		if it.Triage == "fix" {
			it.FixFailures++
		}
		it.Body = strings.TrimRight(it.Body, "\n") + "\n\n" + note + "\n"
		it.Status = todopkg.StatusDoing
		it.Closed, it.ClosedBy = nil, ""
		if _, err := todopkg.RepoStore(root).Save(it); err != nil {
			return "", fmt.Errorf("record rejection on story: %w", err)
		}
		weaveStoryAppend(s, actor, "decision", note)
		// A linked run is host-local. Keep the board decision even if its
		// queue disappeared, and report the missed projection to the caller.
		var missed []string
		for _, link := range s.Runs {
			dir, err := weaveQueueDirForSprintRun(link)
			if err != nil {
				if link.Story == it.ID {
					missed = append(missed, fmt.Sprintf("%s#%d: %v", link.Repo, link.ID, err))
				}
				continue
			}
			q, err := loadWeaveQueue(dir)
			if err != nil {
				if link.Story == it.ID {
					missed = append(missed, fmt.Sprintf("%s#%d: %v", link.Repo, link.ID, err))
				}
				continue
			}
			run := findWeaveItem(q, link.ID)
			if run == nil || (!link.Born.IsZero() && !link.Born.Equal(run.Created)) {
				continue
			}
			matched := link.Story == it.ID && (run.Register == "" || run.Register == it.ID)
			if link.Story == "" {
				matched = run.Register == it.ID || (run.Register == "" && it.Weave == run.ID && filepath.Clean(q.Root) == filepath.Clean(root))
			}
			if !matched {
				continue
			}
			err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
				item := findWeaveItem(q, link.ID)
				if item == nil || (!link.Born.IsZero() && !link.Born.Equal(item.Created)) || item.Register != run.Register {
					return fmt.Errorf("linked run changed")
				}
				weaveAppendComment(item, actor, "decision", note)
				return nil
			})
			if err != nil {
				missed = append(missed, fmt.Sprintf("%s#%d: %v", link.Repo, link.ID, err))
			}
		}
		if err := recordStoryClaim(id, it.ID, worker, it.Title); err != nil {
			missed = append(missed, "claim not restored: "+err.Error())
		}
		if err := notifySprintParticipant(s, actor, worker, note); err != nil {
			missed = append(missed, "worker not notified: "+err.Error())
		}
		line := fmt.Sprintf("sprint #%d: rejected story %s — returned to doing for %s", id, short, worker)
		if len(missed) != 0 {
			line += "; " + strings.Join(missed, "; ")
		}
		return line, nil
	})
}

func notifySprintParticipant(s *weaveStory, from, to, body string) error {
	to = strings.TrimSpace(to)
	if to == "" || strings.EqualFold(to, from) {
		return nil
	}
	n := bus.Notification{Principal: from, Topic: sprintTopic(s.ID), To: to, Body: body, Priority: bus.DeliveryQueued}
	if s.Contact != nil {
		n.Room = s.Contact.Ref
	}
	return bus.Publish(n)
}

// sprintStoryClosureAudit keeps lifecycle completion about durable state, not
// review ceremony: every story must be closed, but no acceptance note or test
// artifact is mandatory when the sprint has no applicable verification gate.
func sprintStoryClosureAudit(s *weaveStory) error {
	for _, root := range sprintDeclaredStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return fmt.Errorf("sprint #%d cannot check stories in %s: %w", s.ID, root, err)
		}
		for _, it := range items {
			if it.Sprint != s.ID {
				continue
			}
			if !todopkg.IsClosed(it.Status) {
				return fmt.Errorf("sprint #%d cannot end — story %s is still %s; close it or move it to another sprint", s.ID, it.ID, it.Status)
			}
		}
	}
	return nil
}

// unclaimedSubmitHint is the refusal for submitting a story nobody claimed.
//
// A placeholder identity ("conductor" is the fallback when no agent identity
// is set) is never suggested: claim refuses it, so the hint would be a dead
// end. The caller is pointed at the agent roster instead.
func unclaimedSubmitHint(id int64, storyID, who string) string {
	if isPlaceholderConductorName(who) {
		return fmt.Sprintf("story %s is unclaimed — run `bashy sprint claim %d %s --owner NAME` "+
			"(NAME from `bashy agent list`) before submission", storyID, id, storyID)
	}
	return fmt.Sprintf("story %s is unclaimed — run `bashy sprint claim %d %s --owner %s` before submission", storyID, id, storyID, who)
}

// storyHolderCloneOf reports whether claimant is a catalog-verified ephemeral
// clone of holder. The catalog record is the evidence; the name is never parsed.
func storyHolderCloneOf(holder, claimant string) bool {
	a, ok := fleetCatalog().Agent(claimant)
	return ok && a.Ephemeral && a.ClonedFrom != "" && strings.EqualFold(a.ClonedFrom, holder)
}

// Release only the calling episode's project lock. Neither --as nor the
// conductor's display name authorizes releasing another session's lock.
func releaseSprintRepo(cmd *cobra.Command) {
	if err := coord.Release(coord.DefaultDir(), coord.Self()); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "repo claim remains: %v; run bashy claim release\n", err)
	}
}

func hasPendingStory(s *weaveStory, who string) bool {
	for _, root := range sprintStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return true
		}
		for _, it := range items {
			if storyBelongsToSprint(it, s) && strings.EqualFold(it.Assignee, who) && !todopkg.IsClosed(it.Status) && !sprintSubmissionEvidence(s, it.ID) {
				return true
			}
		}
	}
	return false
}

// storySave is a story write held until the sprint card commits (Sprint
// 908). The card is the record of a submission or an acceptance, so the
// story is written only once the card has it: a failed card write leaves the
// story untouched, and nothing has to be rolled back.
type storySave struct {
	root string
	it   *issue.Issue
}

func (p storySave) apply(verb string, id int64) error {
	if p.it == nil {
		return nil
	}
	if _, err := todopkg.RepoStore(p.root).Save(p.it); err != nil {
		short := shortSprintStoryID(p.it.ID)
		retry := fmt.Sprintf("bashy sprint %s %d %s", verb, id, p.it.ID)
		if verb == "submit" {
			retry += ` -m "<the same evidence>"`
		}
		return fmt.Errorf("sprint %s: sprint #%d recorded it, but saving story %s as %s failed: %w — rerun `%s` to write the story again",
			verb, id, short, p.it.Status, err, retry)
	}
	return nil
}
