package team

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/spf13/cobra"
)

// Holds are ordered oldest first. The stored assignment remains the fallback
// below the first session, including when it is vacant.
type assistantHold struct {
	Holder  string        `json:"holder"`
	Session string        `json:"session_digest"`
	Idle    time.Duration `json:"idle_ns"`
	Expires time.Time     `json:"expires"`
}

func holderName(s string) string {
	if s == "" {
		return "vacant"
	}
	return s
}

func (r roster) holder(n int) string {
	if n == 0 {
		return r.Assistant
	}
	return r.Holds[n-1].Holder
}

func (r roster) assistantLink(now time.Time) Link {
	n := len(r.Holds)
	entry := storedLink(Role{Label: "assistant", ReportsTo: "owner", Scope: "host", Holder: r.holder(n)}, now)
	if n > 0 {
		entry.Interactive = true
		entry.Previous = r.holder(n - 1)
		entry.Expires = r.Holds[n-1].Expires
		entry.Liveness = role.LivenessLive
	}
	return entry
}

func (r *roster) pop(now time.Time, reason string) {
	n := len(r.Holds)
	r.History = append(r.History, fmt.Sprintf("%s return %s -> %s (%s)", now.UTC().Format(time.RFC3339Nano), r.holder(n), holderName(r.holder(n-1)), reason))
	r.Holds = r.Holds[:n-1]
}

func session(holder string) (string, time.Time) {
	id, _ := bus.ExplicitInstanceID(holder)
	inst, err := bus.InstanceStoreFn().Get(id)
	if err != nil || !inst.Counted() {
		return "", time.Time{}
	}
	card, ok := principal.InstanceOwner(inst)
	if !ok {
		return "", time.Time{}
	}
	beat, _ := time.Parse(time.RFC3339Nano, card.Updated)
	return card.SessionClaim, beat
}

// Reconcile before routing, including any displaced sessions that would
// otherwise be restored after they had already gone away.
func (r *roster) refresh(now time.Time) bool {
	changed := false
	for i := len(r.Holds) - 1; i >= 0; i-- {
		h := &r.Holds[i]
		digest, beat := session(h.Holder)
		if digest != "" && digest == h.Session {
			if next := beat.Add(h.Idle); beat.Before(h.Expires) && next.After(h.Expires) {
				h.Expires = next
				changed = true
			}
			if now.Before(h.Expires) {
				continue
			}
		}
		if i == len(r.Holds)-1 {
			r.pop(now, "ended or expired")
		} else {
			r.Holds = slices.Delete(r.Holds, i, i+1)
		}
		changed = true
	}
	return changed
}

// Only take the write lock when a read discovers a transition. Recheck
// under lock so a concurrent takeover cannot be overwritten.
func currentRoster(path string, now time.Time) (roster, error) {
	r, err := load(path)
	if err != nil || !r.refresh(now) {
		return r, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "refresh assistant seat"})
	if err != nil {
		return roster{}, err
	}
	defer lock.Release()
	r, err = load(path)
	if err == nil && r.refresh(now) {
		err = save(path, r)
	}
	return r, err
}

const assignFix = "bashy team assign assistant --to NAME"

func takeSettings(cmd *cobra.Command, path string) (time.Duration, error) {
	cfg := struct {
		Enabled bool   `json:"enabled"`
		Idle    string `json:"idle"`
	}{true, "30m"}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "settings.json"))
	if err == nil {
		err = json.Unmarshal(data, &cfg)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, refuse(commandHelp(cmd), "read team/settings.json: %v", err)
	}
	flags := cmd.Flags()
	if flags.Changed("enabled") {
		cfg.Enabled, _ = flags.GetBool("enabled")
	} else if value := os.Getenv("BASHY_ASSISTANT_TAKEOVER"); value != "" {
		cfg.Enabled, err = strconv.ParseBool(value)
		if err != nil {
			return 0, refuse(commandHelp(cmd), "BASHY_ASSISTANT_TAKEOVER must be true or false")
		}
	}
	if !cfg.Enabled {
		return 0, refuse(assignFix, "assistant takeover is disabled")
	}
	if flags.Changed("idle") {
		cfg.Idle, _ = flags.GetString("idle")
	} else if value := os.Getenv("BASHY_ASSISTANT_IDLE"); value != "" {
		cfg.Idle = value
	}
	idle, err := time.ParseDuration(cfg.Idle)
	if err != nil || idle <= 0 {
		return 0, refuse(commandHelp(cmd), "idle expiry must be a positive duration, for example 30m")
	}
	return idle, nil
}

// ConfirmAssistant is wired to the single-use owner decision in pkg/ask.
var ConfirmAssistant func(context.Context, string, string, func(string)) (string, error)

func newTakeCmd(jsonOut *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use: "take assistant", Short: "Take the assistant seat for this attended session", Args: argsExactly(1),
		Long: `bashy team take assistant gives the seat to this attended agent session.
Type "assistant" at the terminal prompt or, in your own vendor session, pass
--on-instruction "<your words>". The takeover history records the proof as
audit grade and includes the words you supply.
A vendor session uses its vendor session ID or the harness PID and start time.
The seat returns when the harness exits or the idle limit expires.
Bashy-launched sessions can use --ask for an explicit owner decision on the phone.
The latest attended session receives reports and requests within existing assistant rights.
Use bashy team vacate assistant to return the seat early.
Unattended callers use bashy team assign assistant --to NAME through their chain.

Precedence (highest first) is flag, environment, $BASHY_HOME/team/settings.json, default.
  --enabled  BASHY_ASSISTANT_TAKEOVER  enabled  true
  --idle     BASHY_ASSISTANT_IDLE      idle     30m since takeover or last session heartbeat`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "assistant" {
				return refuse(commandHelp(cmd), "only the assistant can be taken here")
			}
			path, err := storePath()
			if err != nil {
				return refuse("bashy inspect", "locate the Bashy home: %v", err)
			}
			idle, err := takeSettings(cmd, path)
			if err != nil {
				return err
			}
			instruction, _ := cmd.Flags().GetString("on-instruction")
			instruction = strings.TrimSpace(instruction)
			askOwner, _ := cmd.Flags().GetBool("ask")
			if err := bus.CheckRoleSession(""); err != nil {
				return err
			}
			actor, _ := currentCaller(false)
			if actor.person {
				return refuse(assignFix, "takeover requires an attended agent session")
			}
			// agentlaunch can stamp a named agent principal without an instance.
			kind, _, _, _ := principal.ParseURN(strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL")))
			launched := actor.instance != "" || kind == principal.KindAgent ||
				os.Getenv("BASHY_INSTANCE_UUID") != "" || os.Getenv("BASHY_SESSION_CLAIM") != ""
			if launched && (instruction != "" || actor.instance == "") {
				return refuse("bashy team take assistant --ask", "bashy-launched workers must ask through their chain (bashy team chain) or request the owner’s confirmation")
			}
			proof := "typed terminal confirmation, audit grade"
			if askOwner {
				if actor.instance == "" || instruction != "" || ConfirmAssistant == nil {
					return refuse(assignFix, "a live Bashy session and an explicit owner answer are required")
				}
			} else if instruction != "" {
				proof = "on instruction " + strconv.Quote(instruction) + ", audit grade"
			} else {
				action := "Take the assistant seat for this session?"
				if actor.instance != "" {
					action = "Take the assistant seat as instance/" + actor.instance + "?"
				}
				if err := steward.ConfirmAttended(cmd.InOrStdin(), cmd.ErrOrStderr(), action, "assistant"); err != nil {
					if !launched {
						return refuse(`bashy team take assistant --on-instruction "<the person's words>"`, "%v", err)
					}
					return refuse(assignFix, "%v", err)
				}
			}
			if actor.instance == "" {
				inst, err := bus.ClaimAdHocSession()
				if err != nil {
					return refuse(assignFix, "takeover requires an attended agent session: %v", err)
				}
				actor = caller{name: inst.Label, instance: inst.UUID}
			} else {
				actor, err = currentCaller(true)
				if err != nil {
					return refuse(assignFix, "%v", err)
				}
			}
			holder := "instance/" + actor.instance
			var expected, digestAtRequest string
			if askOwner {
				expected, _ = CurrentAssistant()
				digestAtRequest, _ = session(holder)
				if digestAtRequest == "" {
					return refuse(assignFix, "session ended")
				}
				title := fmt.Sprintf("Let %s (%s) take over as assistant from %s until exit or %s idle?", actor.name, holder, holderName(expected), idle)
				key := fmt.Sprintf("assistant-take-%x", sha256.Sum256([]byte(holder+"|"+digestAtRequest)))
				id, err := ConfirmAssistant(cmd.Context(), key, title, func(id string) {
					fmt.Fprintln(cmd.ErrOrStderr(), "Waiting for the owner on the board or phone, request", id)
				})
				if err != nil {
					return err
				}
				same, err := currentCaller(true)
				if id == "" || err != nil || same.instance != actor.instance {
					return refuse(assignFix, "no valid confirmation for this session")
				}
				proof = "owner confirmation " + id
			}
			var result Link
			var previous, supervisor string
			_, err = update(path, func(r *roster, g graph) (mutation, error) {
				now := time.Now().UTC()
				digest, _ := session(holder)
				if digest == "" {
					return mutation{}, refuse(assignFix, "no live session claim for %s", holder)
				}
				supervisor = g["steward"].address()
				previous = g["assistant"].Holder
				if askOwner && (previous != expected || digestAtRequest != digest) {
					return mutation{}, refuse(assignFix, "assistant or session changed while waiting")
				}
				r.Holds = slices.DeleteFunc(r.Holds, func(h assistantHold) bool { return h.Holder == holder })
				r.Holds = append(r.Holds, assistantHold{holder, digest, idle, now.Add(idle)})
				result = r.assistantLink(now)
				r.History = append(r.History, fmt.Sprintf("%s take %s -> %s until %s (%s)", now.Format(time.RFC3339Nano), holderName(previous), holder, result.Expires.Format(time.RFC3339Nano), proof))
				return mutation{verb: "take", actor: actor, role: result.Role}, nil
			})
			if err != nil {
				return refuse("bashy team show", "take assistant: %v", err)
			}
			var failures error
			for _, to := range slices.Compact([]string{previous, supervisor}) {
				if to == "" {
					continue
				}
				if err := bus.Publish(bus.Notification{Principal: holder, To: to, Body: seatLine(result)}); err != nil {
					failures = errors.Join(failures, fmt.Errorf("notify %s: %w", to, err))
				}
			}
			if failures != nil {
				return refuse("bashy team show", "assistant seat taken but notices failed: %v", failures)
			}
			if *jsonOut {
				return writeJSON(cmd, result)
			}
			fmt.Fprintln(cmd.OutOrStdout(), seatLine(result))
			return nil
		},
	}
	cmd.Flags().Bool("ask", false, "ask the owner to confirm on the board or paired phone")
	cmd.Flags().Bool("enabled", true, "allow attended takeover")
	cmd.Flags().String("idle", "30m", "idle expiry duration")
	cmd.Flags().String("on-instruction", "", "record the person's words requesting takeover in their own vendor session")
	return cmd
}
