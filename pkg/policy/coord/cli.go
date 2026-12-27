// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	bus "github.com/qiangli/yoke/pkg/bus/event"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/prune"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

// ExitConflict is the exit status of a refused claim, shared with the git
// write guard so a script tests one number for "someone else holds it".
const ExitConflict = 9

// claimPublish is the bus seam `claim request` sends through.
var claimPublish = bus.Publish

// exitError carries a process exit status through cobra's error plumbing.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }
func (e *exitError) ExitCode() int { return e.code }

// refuse reports a conflict the way an agent can act on it: the explanation on
// stderr (the JSON document on stdout under --json) and exit 9. Any other
// error passes through untouched.
func refuse(cmd *cobra.Command, err error) error {
	var conflict *Conflict
	if !errors.As(err, &conflict) {
		return err
	}
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		if b, jerr := conflict.JSON(); jerr == nil {
			fmt.Fprintln(cmd.OutOrStdout(), string(b))
		}
	} else {
		fmt.Fprint(cmd.ErrOrStderr(), conflict.Error())
	}
	return &exitError{code: ExitConflict, err: conflict}
}

// childEnd passes on how the command under a claim ended: its status is that of
// the claim, and what it had to say it has said itself.
func childEnd(cmd *cobra.Command, err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	code := exit.ExitCode()
	if s, ok := exit.Sys().(interface {
		Signaled() bool
		Signal() syscall.Signal
	}); ok && s.Signaled() {
		code = 128 + int(s.Signal())
	}
	return &exitError{code: code, err: err}
}

// targetRef reads a claim target. --kind K NAME claims NAME ad hoc under K
// exactly as written; otherwise "kind:NAME" names its kind and a bare NAME is a
// name ref, which the engine resolves to a registered resource (by name or
// alias) before it falls back to a plain host-local name.
func targetRef(cmd *cobra.Command, arg string) Ref {
	if kind, _ := cmd.Flags().GetString("kind"); strings.TrimSpace(kind) != "" {
		return Ref{Kind: strings.TrimSpace(kind), Name: strings.TrimSpace(arg)}
	}
	return ParseRef(arg)
}

func ctxOf(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

// shown is a claim's address as a user types it: a bare name for the default
// kind, kind:name otherwise, the project label for a project claim.
func shown(c *Claim) string {
	if len(c.PathNames) > 0 {
		return claimParty(c).display(c.Address()).String()
	}
	return shownTarget(c)
}

// A single spelling may refresh or release multiple resolved targets.
func shownTarget(c *Claim) string {
	if c.Resource == "" {
		return c.Project
	}
	if a := c.Address(); a.Kind != KindName {
		return a.String()
	}
	return c.Resource
}

// NewClaimCmd builds `bashy claim` — ONE verb, subcommands for the rest.
//
// One verb, not three (claim / claims / release), because the Command Atlas asks of
// every front-door verb: which stage do you serve that nothing else already does?
// "Take a claim", "list claims" and "release a claim" are one concern, and giving
// each its own top-level word is exactly the accretion the coherence pass exists to
// stop.
func NewClaimCmd(roots func() []string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "claim [kind:]NAME [-- command...]",
		Short: "hold a project or named shared resource while you work",
		Long: `claim lets agents take turns on a project or shared resource.

It exists because that is not hypothetical. Two agent sessions worked these repos
with no coordinator: one swept the other's STAGED submodule pins into its own commit,
landing an untested engine regression that took the release gate from 86/86 to 85/86.
The other found an unexplained edit in the tree and had to guess whose it was.
Neither could see that the other existed.

Communication is not coordination — two agents chatting politely still stomp one
another's git index. What prevents collision is isolation, then a claim, then a gate.
This is the middle one.

SCOPE IS A PATH SET, not a repo. That regression proves why: the bug lived in one
repo, the gate that would have caught it in a second, and the pin that carried it in
a third. A claim on any one .git root would have prevented nothing. So a claim covers
the PROJECT — the repo plus the siblings it depends on — and two claims conflict when
their path sets INTERSECT. With no argument, claim holds the current project.

A TARGET names one shared thing, as KIND:NAME. A bare NAME resolves in order: a
registered resource (by name or alias), then an ad-hoc host-local name. KIND:NAME
uses that kind — path:/w/app, or any kind the registry derives (model:NAME,
command:NAME). --kind K NAME claims ad hoc under K without registering anything.

A RESOURCE is how an operator names something agents must not use at the same
time. Register it once, claim it by name:

  bashy resource add openai-models --kind model gpt-x gpt-y
  bashy claim openai-models

The resource carries its members and the kind it is held under, so the claim
conflicts with a claim on any of them — a direct model:gpt-x included.

The detached form is a lease across agent invocations; ` + "`bashy claim TARGET -- COMMAND`" + ` is a
kernel-backed hold for the child lifetime (asked for again inside that child, it is
there already and the command runs at once); and ` + "`story:<sprint>/<id>`" + ` is an announce-mode
hold with no TTL. Pass ` + "`--story [SPRINT/]STORY_ID`" + ` (defaulting to $WEAVE_STORY inside
a weave run) when a lease serves one story: closing that story (` + "`sprint accept`" + `,
` + "`todo done`" + `, ` + "`wontfix`" + `, or moving off a sprint) or ending its sprint automatically
reclaims the story claim and any linked lease holds. Every claim carries an EPOCH,
a fencing token that rises each time the claim changes hands; release and refresh
accept --epoch to act only on the claim you meant.

A path: claim covers a file or folder. Other claims on the same path, its
parents or its contents conflict, including project claims. Bashy keeps the
given name and resolves symlinks, .. and trailing slashes through the existing
part of the path. Case matches where the disk ignores it. Do not rely on
matching Unicode forms, unreadable folders or /System/Volumes/Data aliases.
A claim of a path below a link follows the link as it points now.
An older bashy asking by link name and a newer bashy asking by real path
do not exclude each other, whichever asks first. Everyone should use the
same version or the real path.
A path: claim does not restrict what commands may write or prevent ordinary
file edits. Use # Writes only: in a script to limit its writes.

Only sessions that bashy recognizes as agent sessions get automatic git
checks. On the first guarded git write, bashy takes a project claim silently.
If another holder has an overlapping claim, bashy stops the write. Explicit
claims check for conflicts in any session. A refusal
prints who holds it and how to reach them on stderr and exits 9 (--json prints the
bashy-claim-conflict-v1 document instead).`,
		Example: `  bashy claim                     # take/refresh the claim on this project
  bashy claim do1 --intent "sprint 251 tests" --story 251/a1b2c3d4
  bashy claim do1 -- make test       # hold do1 for the child lifetime
  bashy resource add openai-models --kind model gpt-x gpt-y
  bashy claim openai-models          # a registered resource, by name
  bashy claim model:gpt-x --wait 10m # a registry-derived kind, waiting for the holder
  bashy claim --kind path /w/app     # ad hoc, nothing registered
  bashy claim list                # who is working right now, and where?
  bashy claim show yoke --json    # inspect one held claim without acquiring it
  bashy claim request openai-models -m "need it for a 5 minute eval"
  bashy claim refresh do1         # heartbeat a long-held lease
  bashy claim release do1         # let someone else have the resource
  bashy claim prune               # list lapsed claims
  bashy claim prune --apply       # clear them if still lapsed
  bashy claim prune --stories-closed         # preview claims + copies of closed stories
  bashy claim prune --stories-closed --apply # clear verified closed-story leftovers`,
		Args: func(cmd *cobra.Command, args []string) error {
			dash := cmd.ArgsLenAtDash()
			if dash >= 0 {
				if dash != 1 || len(args) < 2 {
					return fmt.Errorf("usage: bashy claim [kind:]NAME -- COMMAND [ARG...]")
				}
				return nil
			}
			if len(args) > 1 {
				return fmt.Errorf("claim accepts one target; use -- before a child command")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			intent, _ := cmd.Flags().GetString("intent")
			story, _ := cmd.Flags().GetString("story")
			if !cmd.Flags().Changed("story") && strings.TrimSpace(story) == "" {
				story = strings.TrimSpace(os.Getenv("WEAVE_STORY"))
			}
			force, _ := cmd.Flags().GetBool("force")
			wait, _ := cmd.Flags().GetDuration("wait")
			asJSON, _ := cmd.Flags().GetBool("json")
			ctx := ctxOf(cmd)
			candidate, _ := cmd.Flags().GetString("candidate")
			evidence, _ := cmd.Flags().GetString("evidence-dir")
			if (candidate != "" || evidence != "") && (candidate == "" || evidence == "" || cmd.ArgsLenAtDash() < 0) {
				return fmt.Errorf("claim: --candidate and --evidence-dir must be supplied together with a child command")
			}
			if cmd.ArgsLenAtDash() >= 0 {
				if force {
					return fmt.Errorf("--force is not valid with a child-scoped kernel hold")
				}
				child := exec.CommandContext(ctx, args[1], args[2:]...)
				child.Stdin = cmd.InOrStdin()
				child.Stdout = cmd.OutOrStdout()
				child.Stderr = cmd.ErrOrStderr()
				req := (Request{Ref: targetRef(cmd, args[0]), Holder: Self(), Intent: intent, Story: story, Mode: ModeAttached, Wait: wait}).Prepare()
				if evidence == "" {
					if done, held := req.HeldAround(); held {
						defer done()
						return childEnd(cmd, child.Run()) // the claim stays with the command around this one
					}
				}
				g, l, err := AcquireAttachedRef(ctx, req)
				if err != nil {
					return refuse(cmd, err)
				}
				claimStoryOnBoard(cmd, story, g.Claim)
				within, err := openAround(DefaultDir(), g.Claim)
				if err != nil {
					return errors.Join(err, ReleaseAttached(DefaultDir(), g.Claim, l))
				}
				child.Env = within.env(os.Environ())
				runErr := runEvidence(child, g.Claim, evidence, candidate)
				closeErr := within.close(ctx, cmd.ErrOrStderr(), shown(g.Claim))
				releaseErr := errors.Join(closeErr, ReleaseAttached(DefaultDir(), g.Claim, l))
				if runErr != nil {
					return childEnd(cmd, runErr)
				}
				return releaseErr
			}
			var g Grant
			var err error
			if len(args) == 1 {
				g, err = AcquireRef(ctx, Request{
					Ref: targetRef(cmd, args[0]), Holder: Self(), Intent: intent, Story: story, Force: force, Wait: wait,
				})
			} else {
				g, err = store{DefaultDir()}.acquireWait(ctx, acquireSpec{
					req:    Request{Holder: Self(), Intent: intent, Story: story, Force: force},
					legacy: true, roots: roots(),
				}, wait)
			}
			if err != nil {
				return refuse(cmd, err)
			}
			claimStoryOnBoard(cmd, story, g.Claim)
			c := g.Claim
			if asJSON {
				b, _ := json.MarshalIndent(c, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}
			if c.Resource == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "claim: %s held by %s (%d root(s))\n",
					c.Project, c.Holder.Name, len(c.Roots))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "claim: %s held on %s by %s (%s, epoch %d)\n",
				shown(c), c.Holder.Host, c.Holder.Name, c.Mode, g.Epoch)
			return nil
		},
	}
	cmd.Flags().String("intent", "", "what you are doing (shown to whoever collides with you)")
	cmd.Flags().String("story", "", "[sprint/]story-id this claim serves (default $WEAVE_STORY); auto-released on story close")
	cmd.Flags().Bool("force", false, "take it even if someone else holds it (recorded)")
	cmd.Flags().Duration("wait", 0, "join the host-local FIFO queue for up to this duration")
	cmd.Flags().String("candidate", "", "caller-supplied candidate identity for isolated child evidence")
	cmd.Flags().String("evidence-dir", "", "parent directory for fresh per-attempt child output and claim provenance")
	cmd.PersistentFlags().String("kind", "", "claim NAME ad hoc under this kind without registering it (e.g. --kind path /w/app)")
	cmd.Flags().Bool("json", false, "emit the claim, or the conflict document on refusal")

	list := &cobra.Command{
		Use:   "list",
		Short: "who is working right now, and where?",
		Long: `list answers a question that nothing in this codebase could answer before it:
WHO IS WORKING RIGHT NOW, AND WHERE?

weave knew about its own issues. sprint knew about its own board. Nothing knew about
a plain agent session a human launched in a terminal — which is precisely how two
sessions became invisible to each other.

Claims held in other backends (a sprint, a steward seat) are listed too. EPOCH is
the claim's fencing token. IDLE is time since the last claim heartbeat.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			asJSON, _ := cmd.Flags().GetBool("json")
			claims, err := List(DefaultDir())
			if err != nil {
				return err
			}
			now := time.Now()
			cards, _ := room.PeekMembers()
			for _, c := range claims {
				c.normalize()
				if stop := room.TurnFor(cards, c.Holder.Name, now); stop != nil {
					c.TurnStatus = stop.String()
				}
				c.ScriptEnded = c.scriptState() == role.LivenessLapsed
				if c.Live(now) {
					last := c.Heartbeat
					if last.IsZero() {
						last = c.AcquiredAt
					}
					if !last.IsZero() {
						c.Idle = max(0, now.Sub(last)).Truncate(time.Second).String()
					}
				}
			}
			if asJSON {
				if claims == nil {
					claims = []*Claim{}
				}
				b, _ := json.MarshalIndent(claims, "", "  ")
				fmt.Fprintln(cmd.OutOrStdout(), string(b))
				return nil
			}
			if len(claims) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "claim: nobody is working on this host")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "HOLDER\tKIND\tNAME\tSTATE\tMODE\tEPOCH\tIDLE\tINTENT")
			for _, c := range claims {
				state := c.TurnStatus
				if c.ScriptEnded {
					state = "ended"
				}
				if state == "" {
					state = string(c.Liveness(now))
				}
				mode := c.Mode
				if c.Resource == "" {
					mode = "project"
				}
				epoch := "-"
				if c.Epoch > 0 {
					epoch = strconv.FormatUint(c.Epoch, 10)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					c.Holder.Name, c.Kind, shown(c), state, mode, epoch, c.Idle, c.Intent)
			}
			return w.Flush()
		},
	}
	list.Flags().Bool("json", false, "emit the claims")

	release := &cobra.Command{
		Use:   "release [[kind:]NAME]",
		Short: "drop this session's project claim or a held target",
		Long: `release drops a claim you hold. With no argument it drops this session's
project claim. --epoch N acts only if the claim is still at that epoch — if it
was taken over, or you released and re-acquired it since, release fails with a
fencing error rather than dropping a claim you no longer held; epoch 0 (the
default) means your current claim. Both forms honour it.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			epoch, _ := cmd.Flags().GetUint64("epoch")
			var err error
			var found bool
			what := "project claim"
			if len(args) == 1 {
				ref := mapBare(normRef(targetRef(cmd, args[0])))
				what = ref.String()
				if err := ctxOf(cmd).Err(); err != nil {
					return err
				}
				claims, err := (store{DefaultDir()}).update(ref, Self(), epoch, true)
				if err != nil {
					return refuse(cmd, err)
				}
				found = len(claims) > 0
				if ref.Kind == "path" && found {
					for _, c := range claims {
						fmt.Fprintf(cmd.OutOrStdout(), "claim: released %s\n", shownTarget(c))
					}
					return nil
				}
			} else {
				found, err = releaseProject(DefaultDir(), Self(), epoch)
			}
			if err != nil {
				return refuse(cmd, err)
			}
			if !found {
				fmt.Fprintf(cmd.OutOrStdout(), "claim: nothing held under this name (%s)\n", what)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "claim: released %s\n", what)
			return nil
		},
	}
	release.Flags().Uint64("epoch", 0, "release only if the claim is still at this epoch (0 = my current claim)")

	refresh := &cobra.Command{
		Use:   "refresh [kind:]NAME",
		Short: "heartbeat a claim you hold so it does not lapse",
		Long: `refresh is the explicit heartbeat: it extends a lease you already hold without
changing its epoch. It never takes a claim — a target you do not hold, or one
taken over since --epoch N, is refused.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			epoch, _ := cmd.Flags().GetUint64("epoch")
			ref := targetRef(cmd, args[0])
			if err := ctxOf(cmd).Err(); err != nil {
				return err
			}
			claims, err := (store{DefaultDir()}).update(ref, Self(), epoch, false)
			if err != nil {
				return refuse(cmd, err)
			}
			for _, c := range claims {
				fmt.Fprintf(cmd.OutOrStdout(), "claim: refreshed %s (epoch %d)\n", shownTarget(c), c.Epoch)
			}
			return nil
		},
	}
	refresh.Flags().Uint64("epoch", 0, "refresh only if the claim is still at this epoch (0 = my current claim)")

	var requestMessage string
	request := &cobra.Command{
		Use:   "request [[kind:]NAME]",
		Short: "Ask the live holder to review/merge or release a claim",
		Long: `request does not steal or bypass a claim. It finds the live holder of TARGET
(or, with no argument, the live owner whose path set conflicts with this project)
and sends that identity a durable, urgent coordination message through the Bashy
bus. The owner decides whether to merge, sequence, hand off, or release; until then
the claim keeps refusing.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			self := Self()
			from := strings.TrimSpace(self.Name)
			if from == "" {
				from = "agent"
			}
			var holder, body string
			if len(args) == 1 {
				ref := targetRef(cmd, args[0])
				var conflict *Conflict
				// ConflictFor, not Guard: the question is who the caller cannot
				// TAKE this from, and an acquisition refuses an announce-mode
				// claim that a Guard would wave through.
				if err := ConflictFor(ctxOf(cmd), self, Use{Kind: ref.Kind, Name: ref.Name}); !errors.As(err, &conflict) {
					if err != nil {
						return err
					}
					return fmt.Errorf("no live holder of %s other than you; take it with `bashy claim%s`", ref, shellWords(refArgs(ref)))
				}
				holder = conflict.holder()
				body = fmt.Sprintf("CLAIM REQUEST: %s asks you to release or sequence %s", from, conflict.Claim.Address())
			} else {
				claims, err := List(DefaultDir())
				if err != nil {
					return err
				}
				var conflict *Claim
				for _, c := range claims {
					if c.Conflicts(roots(), self, time.Now()) {
						conflict = c
						break
					}
				}
				if conflict == nil {
					return fmt.Errorf("no live conflicting project claim; take it with `bashy claim --intent <work>`")
				}
				holder = conflict.Holder.Name
				body = fmt.Sprintf("MERGE REQUEST: %s requests review/merge sequencing or release of the %s project claim", from, conflict.Project)
			}
			to := strings.TrimSpace(holder)
			if to == "" {
				return fmt.Errorf("conflicting claim has no addressable owner name")
			}
			if m := strings.TrimSpace(requestMessage); m != "" {
				body = m
			}
			if err := claimPublish(bus.Notification{Principal: from, To: to, Body: body, Priority: bus.DeliveryInterrupt}); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "claim request: sent to %s; write lock remains enforced until that owner coordinates or releases\n", to)
			return nil
		},
	}
	request.Flags().StringVarP(&requestMessage, "message", "m", "", "merge/sequencing request (default names requester and target)")

	pruneCmd := prune.NewNounCommand(ClaimPruner{})
	pruneCmd.Short = "List lapsed claims (or --stories-closed leftovers); --apply removes verified items"
	var storiesClosed bool
	pruneCmd.Flags().BoolVar(&storiesClosed, "stories-closed", false, "reclaim claims and settled run/grade copies of closed or provably missing stories")
	basePruneRunE := pruneCmd.RunE
	pruneCmd.RunE = func(c *cobra.Command, args []string) error {
		if !storiesClosed {
			return basePruneRunE(c, args)
		}
		apply, _ := c.Flags().GetBool("apply")
		dryRun, _ := c.Flags().GetBool("dry-run")
		asJSON, _ := c.Flags().GetBool("json")
		olderStr, _ := c.Flags().GetString("older")
		if apply && dryRun {
			return fmt.Errorf("--apply and --dry-run cannot be combined")
		}
		opt := prune.Options{Apply: apply, JSON: asJSON}
		if olderStr != "" {
			var err error
			opt.Older, err = prune.ParseOlder(olderStr)
			if err != nil {
				return err
			}
		}
		if ClosedStories == nil {
			return fmt.Errorf("claim prune --stories-closed: story store wiring is unavailable in this binary")
		}
		ctx := ctxOf(c)
		items, err := ClosedStories.DryRunClosedStories(ctx, DefaultDir(), opt)
		if err != nil {
			return err
		}
		if items == nil {
			items = []prune.Item{}
		}
		result := prune.Result{Noun: "claim", Applied: apply, Items: items}
		if apply {
			result.Counts, err = ClosedStories.ApplyClosedStories(ctx, DefaultDir(), items)
			if err != nil {
				return err
			}
		}
		if asJSON {
			return json.NewEncoder(c.OutOrStdout()).Encode(result)
		}
		prune.PrintItems(c.OutOrStdout(), items, apply, result.Counts)
		return nil
	}

	show := &cobra.Command{
		Use:   "show [kind:]NAME",
		Short: "inspect one held claim without acquiring it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			claims, err := List(DefaultDir())
			if err != nil {
				return err
			}
			want := (Request{Ref: targetRef(cmd, args[0])}).Prepare()
			for _, c := range claims {
				c.normalize()
				key := c.Resource
				if key == "" {
					key = c.Project
				}
				if shown(c) != args[0] && c.Kind+":"+key != args[0] &&
					!want.matchesPath(c) {
					continue
				}
				asJSON, _ := cmd.Flags().GetBool("json")
				if asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(c)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s held by %s on %s (%s, epoch %d): %s\n",
					shown(c), c.Holder.Name, c.Holder.Host, c.Mode, c.Epoch, c.Intent)
				return nil
			}
			return fmt.Errorf("claim %q is not held", args[0])
		},
	}
	show.Flags().Bool("json", false, "emit the selected claim as JSON")
	cmd.AddCommand(list, show, request, release, refresh, pruneCmd, NewQueueCommand())
	return cmd
}

// Enforce is the decision the shell middleware asks for on every write.
//
// It returns nil when the write may proceed (the claim is taken silently), and a
// *Conflict when someone else holds the project. `force` comes from
// BASHY_CLAIM_FORCE, and it is recorded rather than hidden — an override nobody can
// see is an override nobody can audit.
func Enforce(roots []string, intent string) error {
	force := os.Getenv("BASHY_CLAIM_FORCE") != "" && os.Getenv("BASHY_CLAIM_FORCE") != "0"
	return enforce(DefaultDir(), roots, Self(), intent, force)
}

// enforce lets a write pass where the caller already holds the place under a
// kernel lock, as in `bashy claim path:"$PWD" -- bash work.sh`. A project claim
// beside that hold would stand in the queue behind the very agents that wait
// for the hold, and would keep them out after it ended. Where the hold does not
// cover all of the roots, the whole request goes the usual way.
func enforce(dir string, roots []string, self principal.Ref, intent string, force bool) error {
	paths := projectPaths(roots)
	if !force {
		covered := false
		err := withDirLock(dir, func() (err error) { // no claim changes hands meanwhile
			if _, err = readQueue(dir); err != nil {
				return err // a damaged queue is told to everybody
			}
			covered, err = underOwnHold(dir, paths, self)
			return err
		})
		if err != nil || covered {
			return err
		}
	}
	_, err := (store{dir}).acquire(acquireSpec{
		req:    Request{Holder: self, Intent: intent, Force: force, Members: slices.Concat(paths...)},
		legacy: true, roots: roots, automatic: true,
	})
	return err
}

// underOwnHold reports whether live holds of self cover every root. The process
// a hold's record names must be alive: a record can outlive its process while a
// successor has the lock already. What somebody else claims too is not covered,
// whatever self holds.
func underOwnHold(dir string, roots [][]string, self principal.Ref) (bool, error) {
	all, err := listFiles(dir) // passes over what it cannot read
	if err != nil || len(roots) == 0 {
		return false, err
	}
	if _, err := (fileBackend{dir: dir}).Load(holderKey(self)); err != nil {
		return false, err // the usual way tells of it, so this way must too
	}
	now := time.Now().UTC()
	repo := effectiveKind(Ref{Kind: kindRepo})
	covered := func(names []string) bool {
		held, want := false, party{kind: repo, members: names}
		for _, c := range all {
			if !sameHolder(c.Holder, self) {
				if !c.Liveness(now).Takeable() && kindsConflict(want, claimParty(c)) {
					return false
				}
				continue
			}
			kind := claimParty(c).kind
			if held || c.Mode != ModeAttached || kind.domain() != repo.domain() || kind.Match != MatchPath {
				continue
			}
			owner, locked := lockfile.Owner(keyedLockPath(dir, c.Address()))
			if !locked || c.PID <= 0 || owner.PID != c.PID || owner.Name != c.Holder.Name || !room.PidAlive(c.PID) {
				continue
			}
			for _, m := range c.Members {
				for _, root := range names {
					held = held || m != "" && under(m, root)
				}
			}
		}
		return held
	}
	for _, root := range roots {
		if !covered(root) {
			return false, nil
		}
	}
	return true, nil
}

// StoryClaimed is set by pkg/weave (Sprint 938, story 561e6c2d): a resource
// claim taken for a story claims that story on the sprint board for the
// caller, when the story is still todo or ready in a running sprint and the
// caller holds the sprint's lease or is the story's assignee. It returns one
// line for the caller, or "" when the board is left as it was. The resource
// claim itself never depends on it.
var StoryClaimed func(story, holder, resource string) string

func claimStoryOnBoard(cmd *cobra.Command, story string, c *Claim) {
	if strings.TrimSpace(story) == "" || StoryClaimed == nil || c == nil {
		return
	}
	if line := StoryClaimed(story, c.Holder.Name, shown(c)); line != "" {
		fmt.Fprintln(cmd.ErrOrStderr(), line)
	}
}
