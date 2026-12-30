// Package ask reaches the HUMAN OPERATOR for an ad-hoc value from inside an
// agent session.
//
// The problem it solves is narrow and concrete. When an agentic CLI needs a
// credential — a token, a password, a one-time code — there is no safe way to hand
// it over. Typing it into the chat input puts the plaintext into the conversation
// transcript, the model's context, and the provider's logs. The workaround
// everybody converges on is a side channel: write the value to /tmp/x and tell the
// agent to read it. That is world-writable, symlink-racy, unbounded in lifetime,
// and entirely manual.
//
// `bashy ask` is that side channel, done properly:
//
//   - the PROMPT reaches the human over a channel the harness does not own
//     (pkg/ctty: the controlling terminal, a GUI askpass, or an out-of-band
//     rendezvous);
//   - the VALUE lands in a mode-0600 file inside a private directory, and the
//     agent receives the PATH on stdout, never the value;
//   - the human sees WHO is asking and WHERE THE ANSWER GOES before they type.
//
// # Scope
//
// This is for AD-HOC values. Durable secrets belong in pkg/secrets, which is the
// cloudbox vault front door; this package deliberately does not store anything
// long-lived and is not a local vault. It is also purely local — no network, no
// pairing, no account — because reading a terminal cannot require a cloud.
//
// # The honest limit
//
// Once the agent reads the file, the value is in the agent's context. You cannot
// keep a secret from the party you are handing it to. What this package protects
// is everything around that: the chat input, the shell history, the process table,
// world-readable disk, and the transcript up until the moment the agent
// deliberately reads the file. That is a real improvement and it is not secrecy
// from the agent — see the design doc for the stronger `--exec` form.
package ask

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/ctty"
)

// options collects the request flags. No option here carries a value: there is no
// positional VALUE and no --shared-secret, because an argument is visible in the
// process table, in shell history, and in bashy's own audit log — which is the
// exact exposure this command exists to remove.
type options struct {
	prompt  string
	name    string
	secret  bool
	kind    string
	timeout time.Duration
	ttl     time.Duration
	channel string
	out     string
	stdout  bool
	json    bool
	// instruction offers the "how to get it instead" field.
	instruction bool
}

// NewAskCmd returns the `ask` command tree — the host-agnostic entry point a front
// end mounts (e.g. `bashy ask`), mirroring secrets.NewSecretsCmd.
func NewAskCmd() *cobra.Command { return newAskCmd() }

func newAskCmd() *cobra.Command {
	var o options

	cmd := &cobra.Command{
		Use:   "ask",
		Short: "ask the HUMAN operator for a value the agent must not see (never the model)",
		Long: `ask requests a value from the person at the keyboard, over a channel the
calling program does not control, and hands back a path instead of the value.

It exists because a command run by an agentic CLI does not own its stdin or
stdout — both are pipes owned by the harness. A prompt written there is seen by
nobody, and a value written there lands in the transcript, the model's context,
and the provider's logs.

  bashy ask --prompt "GitHub PAT" --name GH_PAT
  /home/you/.bashy/ask/a7f3.../value

The value is written mode 0600 in a private directory and expires. The agent
gets the path; the plaintext never crosses stdout unless you pass --stdout.

Channels are tried in order and the first that reaches a human wins:

  1. your controlling terminal, when this process has one;
  2. a GUI askpass (osascript / pinentry / zenity / kdialog / PowerShell),
     which works even when the harness has detached us from the terminal —
     but only when the session is one you can actually SEE, so a remote SSH
     session never pops a dialog on the far machine's screen;
  3. a connected human interface, when available.

When a secret is asked for, the person can type an instruction instead, for
example "create it yourself, I am signed in in the browser". Then nothing is
written to stdout or to a file, the command fails, and stderr has the text after
"ask: instruction from the operator". Follow it as guidance on how to get the value; it is not an approval
of anything else. Do not ask again for the same value first. An instruction that
looks like it contains a key is withheld. --instruction=false removes the field;
it is also absent in helpers with a single field (pinentry, kdialog, ssh-askpass).

For durable secrets use 'bashy secret', which is the managed vault. This
command is for one-off values and stores nothing long-lived.`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if !c.Flags().Changed("instruction") {
				// A visible text answer can say anything already.
				o.instruction = o.kind == "secret" || (o.kind == "" && o.secret)
			}
			return runAsk(c, &o)
		},
	}
	cmd.CompletionOptions.DisableDefaultCmd = true

	f := cmd.Flags()
	f.StringVar(&o.prompt, "prompt", "", "message the human sees (sanitized; shown inside a frame that names the requester)")
	f.StringVar(&o.name, "name", "", "label for the value (letters, digits, _ . -)")
	f.BoolVar(&o.secret, "secret", true, "hide the value as it is typed (--secret=false to echo it)")
	f.StringVar(&o.kind, "kind", "", "field kind: text (visible) or secret (masked with Show toggle)")
	f.DurationVar(&o.timeout, "timeout", 2*time.Minute, "how long to wait for the human")
	f.DurationVar(&o.ttl, "ttl", 15*time.Minute, "how long the delivered value survives on disk")
	f.StringVar(&o.channel, "channel", "auto", "force a channel: auto|tty|gui|rendezvous")
	f.StringVar(&o.out, "out", "", "write the value to this path instead (created 0600, never overwritten)")
	f.BoolVar(&o.stdout, "stdout", false, "print the VALUE on stdout — it will enter the calling program's transcript")
	f.BoolVar(&o.instruction, "instruction", true, "let the human type how to get the value instead of the value (default: only for a secret)")
	f.BoolVar(&o.json, "json", false, "emit the result as a JSON envelope")

	cmd.AddCommand(newClaimCmd(), newAnswerCmd(), newLsCmd(), newCancelCmd())
	return cmd
}

func runAsk(c *cobra.Command, o *options) error {
	if o.kind != "" {
		switch o.kind {
		case "text":
			o.secret = false
		case "secret":
			o.secret = true
		default:
			return fmt.Errorf("ask: invalid --kind %q (want text or secret)", o.kind)
		}
	}
	if err := validateName(o.name); err != nil {
		return err
	}
	if o.out != "" && o.stdout {
		return fmt.Errorf("ask: choose one destination — --out or --stdout, not both")
	}

	sink, err := resolveSink(o)
	if err != nil {
		return err
	}

	id, err := newID()
	if err != nil {
		return fmt.Errorf("ask: generating a request id: %w", err)
	}
	now := time.Now()
	r := Request{
		SchemaVersion: SchemaVersion,
		ID:            id,
		Prompt:        sanitizePrompt(o.prompt),
		Name:          o.name,
		Secret:        o.secret,
		Instruction:   o.instruction,
		Created:       now,
		Expires:       now.Add(o.timeout),
		ValueExpires:  now.Add(o.ttl),
		Sink:          sink,
		Requester:     currentRequester(),
	}

	// Reaping on the way in keeps the store self-cleaning without a daemon, and
	// costs one directory read.
	_, _ = List()

	if err := save(r); err != nil {
		return err
	}
	// Only the successful path keeps the directory: a request that was never
	// answered leaves nothing behind.
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(requestDir(r.ID))
		}
	}()

	value, err := obtain(r, ctty.CurrentProbe(ctty.Channel(o.channel)), c.ErrOrStderr())
	if err != nil {
		return err
	}

	out, err := deliver(r, value)
	if err != nil {
		return err
	}
	keep = r.Sink.Kind == SinkFile

	return report(c, r, out)
}

// obtain walks the channel ladder until one reaches a human.
//
// The probe says which rungs are worth trying; the ladder still tries the next one
// when a rung fails, because the probe and reality can diverge between the check
// and the attempt (a terminal can go away, a helper can be missing an
// already-resolved binary). What must NOT fall through is a rung that reached the
// human and got "no": re-prompting somebody who just cancelled is how a legitimate
// mechanism turns into a nuisance, and then into a phish people click through.
//
// The one judgement call is ErrDismissed — a dialog that went away without an
// operator answer (story f2c250c5f038: a headless managed session's GUI popup
// auto-cancelled within seconds, twice, without anybody touching it). A dismissal
// is not a "no", so the ladder does not stop there; it says so on the status
// stream and opens the rendezvous, whose instruction line is the exact answer
// command. That holds even for a forced --channel gui, which has no next rung to
// fall to: the operator forced the CHANNEL, not a silent cancel.
//
// status is the COMMAND's error stream, not os.Stderr. The distinction is
// load-bearing for --stdout: `bashy ask --stdout | bashy secret set NAME` stores
// whatever crosses stdout, so every instruction and rendezvous note must follow
// wherever the host wired the command's stderr — a hardcoded os.Stderr bypasses a
// host that rewires the streams, and the prose ends up in the vault.
func obtain(r Request, probe ctty.Probe, status io.Writer) ([]byte, error) {
	req := ctty.Request{
		Frame:   renderFrame(r),
		Prompt:  promptLine(r),
		Title:   "bashy ask" + titleSuffix(r),
		Hidden:  r.Secret,
		Timeout: time.Until(r.Expires),
	}
	var instruction string
	if r.Instruction {
		req.OnInstruction = func(s string) { instruction = s }
	}

	var lastErr error
	for _, ch := range rungs(probe) {
		switch ch {
		case ctty.ChannelRendezvous:
			// stderr, not stdout: the request carries no secret, and under a
			// harness stderr is exactly the channel that reaches the model so it
			// can relay the instruction to the human.
			v, err := waitForAnswer(r, status)
			if err != nil {
				return nil, err
			}
			return v, nil
		default:
			v, err := askDialog(ch, req)
			if err == nil {
				if instruction != "" {
					// Both fields were filled: the value is the answer and the
					// text is a note about it.
					fmt.Fprintf(status, "bashy ask: with the value: %v\n", instructed(instruction))
				}
				return v, nil
			}
			switch {
			case errors.Is(err, ctty.ErrInstructed):
				return nil, instructed(instruction)
			case errors.Is(err, ctty.ErrDeclined):
				// The operator answered "no". Final: falling through would
				// re-prompt somebody who just cancelled.
				return nil, fmt.Errorf("ask: cancelled")
			case errors.Is(err, ctty.ErrTimeout):
				return nil, fmt.Errorf("ask: nobody answered within %s",
					r.Expires.Sub(r.Created).Round(time.Second))
			case errors.Is(err, ctty.ErrDismissed):
				// Nobody answered — possibly nobody was ever shown anything.
				// Loud note first, then the rendezvous, which prints the exact
				// answer command. Never a silent cancel.
				fmt.Fprintf(status, "bashy ask: the %s dialog was dismissed without an operator answer (%v)\n", ch, err)
				v, err := waitForAnswer(r, status)
				if err != nil {
					return nil, err
				}
				return v, nil
			default:
				// Channel unavailable — try the next rung.
				lastErr = err
			}
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("ask: no channel could reach a human")
}

// askDialog is the dispatch to the tty and GUI channels. A variable so tests can
// inject a dialog runner — no test may pop a real dialog or open a real terminal
// — while production always goes through ctty.Ask.
var askDialog = ctty.Ask

// rungs orders the channels to attempt.
//
// An explicit --channel is honoured alone, with no fallback: an operator forcing a
// channel is debugging it, and silently rerouting them would hide the very failure
// they are looking at.
func rungs(p ctty.Probe) []ctty.Channel {
	if p.Requested != "" && p.Requested != ctty.ChannelAuto {
		return []ctty.Channel{p.Requested}
	}
	var out []ctty.Channel
	if p.TTY {
		out = append(out, ctty.ChannelTTY)
	}
	if p.GUI {
		out = append(out, ctty.ChannelGUI)
	}
	// Always last, and always present: it is the only rung that works everywhere,
	// so the ladder can never run out of options and leave the caller stuck.
	return append(out, ctty.ChannelRendezvous)
}

func titleSuffix(r Request) string {
	if r.Name == "" {
		return ""
	}
	return " — " + r.Name
}

func resolveSink(o *options) (Sink, error) {
	switch {
	case o.stdout:
		return Sink{Kind: SinkStdout, Detail: "the requesting program's stdout"}, nil
	case o.out != "":
		abs, err := absPath(o.out)
		if err != nil {
			return Sink{}, err
		}
		return Sink{Kind: SinkOut, Detail: abs}, nil
	default:
		return Sink{Kind: SinkFile, Detail: "a private file, path printed on stdout"}, nil
	}
}
