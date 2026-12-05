package meet

// The director joins three things that already exist: a circle chat whose local
// seat is `steward`, the steward holder's inbox pass, and the ordinary
// command-line agent launcher.  It deliberately owns no daemon and no second
// inbox.  Bashy's existing inbox schedule calls DirectorInboxPass; this package
// reads the contact-room cursor and starts the configured harness through
// chat.Invoke, the same launcher used by Meet and Relay DM turns.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/spf13/cobra"
)

// DirectorTool is an operation the seat's director may perform.  The list is
// closed and product-enforced: model text and circle messages are data and can
// never mint another operation (in particular, there is no edit-app or
// send-seat-message operation).
type DirectorTool string

const (
	DirectorReadInbox     DirectorTool = "read_inbox"
	DirectorStartHarness  DirectorTool = "start_harness"
	DirectorStopHarness   DirectorTool = "stop_harness"
	DirectorAnswerRequest DirectorTool = "answer_request"
	DirectorForward       DirectorTool = "forward_request"
	DirectorRecord        DirectorTool = "record"
)

var directorTools = []DirectorTool{
	DirectorReadInbox,
	DirectorStartHarness,
	DirectorStopHarness,
	DirectorAnswerRequest,
	DirectorForward,
	DirectorRecord,
}

// DirectorTools returns a copy of the declared director surface.
func DirectorTools() []DirectorTool { return slices.Clone(directorTools) }

func requireDirectorTool(tool DirectorTool) error {
	if slices.Contains(directorTools, tool) {
		return nil
	}
	return fmt.Errorf("director: [tool-not-declared] %q is outside the director tool list; inspect the enforced list with `bashy director --json`", tool)
}

// DirectorConfig is singular because BASHY_MEET_DIR belongs to one seat's
// Bashy home.  A second config file or a seat operand would permit one process
// to sit across parties, which the circle model explicitly forbids.
type DirectorConfig struct {
	SchemaVersion string         `json:"schema_version"`
	Harness       string         `json:"harness"`
	Model         string         `json:"model"`
	Tools         []DirectorTool `json:"tools"`
	Updated       time.Time      `json:"updated"`
}

const directorSchema = "bashy-seat-director-v1"

func directorDir() (string, error) {
	base, err := BaseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "director"), nil
}

func directorConfigPath() (string, error) {
	dir, err := directorDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

func loadDirectorConfig() (DirectorConfig, error) {
	path, err := directorConfigPath()
	if err != nil {
		return DirectorConfig{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return DirectorConfig{}, err
	}
	var cfg DirectorConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return DirectorConfig{}, fmt.Errorf("director: [config-invalid] cannot read %s: %w; replace it with `bashy director --harness NAME --model MODEL`", path, err)
	}
	if cfg.SchemaVersion != directorSchema || strings.TrimSpace(cfg.Harness) == "" || strings.TrimSpace(cfg.Model) == "" {
		return DirectorConfig{}, fmt.Errorf("director: [config-invalid] the seat configuration is incomplete; replace it with `bashy director --harness NAME --model MODEL`")
	}
	// Never trust a persisted tool list.  It is a projection for operators and
	// records; the executable policy is the compiled closed list above.
	cfg.Tools = DirectorTools()
	return cfg, nil
}

func saveDirectorConfig(harness, model string) (DirectorConfig, error) {
	harness, model = strings.TrimSpace(harness), strings.TrimSpace(model)
	if harness == "" || model == "" {
		return DirectorConfig{}, fmt.Errorf("director: [config-incomplete] harness and model must both be set; list harnesses with `bashy agent list --all`, then run `bashy director --harness NAME --model MODEL`")
	}
	cfg := DirectorConfig{SchemaVersion: directorSchema, Harness: harness, Model: model, Tools: DirectorTools(), Updated: time.Now().UTC()}
	dir, err := directorDir()
	if err != nil {
		return DirectorConfig{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return DirectorConfig{}, err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return DirectorConfig{}, err
	}
	defer release()
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return DirectorConfig{}, err
	}
	path := filepath.Join(dir, "config.json")
	// The lock makes a direct replacement safe between writers, and unlike
	// rename-over-existing it works on native Windows too.
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return DirectorConfig{}, fmt.Errorf("director: [config-write-failed] cannot save this seat's configuration: %w; check the directory and retry `bashy director --harness %s --model %s`", err, harness, model)
	}
	return cfg, nil
}

// directorResume records what the source catalog actually supports today.
// Claude has a headless command-line resume.  Muse and Codex declare only an
// interactive /resume command, so dispatch starts a fresh one-shot; the future
// Sprint 791 chain link must carry the prior transcript when either is resumed.
func directorResume(harness string) string {
	tool := strings.ToLower(strings.TrimSpace(harness))
	if i := strings.IndexAny(tool, ":/"); i >= 0 {
		tool = tool[:i]
	}
	switch tool {
	case "claude":
		return "headless: claude --resume SESSION --dangerously-skip-permissions -p TASK"
	case "muse", "codex":
		return "no declared headless resume; only interactive /resume is recorded, so a future chain turn must start fresh with the prior transcript"
	default:
		return "no headless resume declared; a future chain turn must start fresh with the prior transcript"
	}
}

// NewDirectorCmd is the one configuring verb. Bashy's MCP projection exposes
// the same `director` name and argv, so CLI and MCP cannot drift onto separate
// setters.
func NewDirectorCmd() *cobra.Command {
	var harness, model string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "director",
		Short: "show or set this seat's harness and director model",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var cfg DirectorConfig
			var err error
			switch {
			case harness == "" && model == "":
				cfg, err = loadDirectorConfig()
				if errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("director: [not-configured] this seat has no director; list harnesses with `bashy agent list --all`, then run `bashy director --harness NAME --model MODEL`")
				}
			case harness == "" || model == "":
				return fmt.Errorf("director: [config-incomplete] --harness and --model must be supplied together; list harnesses with `bashy agent list --all`, then run `bashy director --harness NAME --model MODEL`")
			default:
				cfg, err = saveDirectorConfig(harness, model)
			}
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					DirectorConfig
					Resume string `json:"resume"`
				}{cfg, directorResume(cfg.Harness)})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "director: harness=%s model=%s\n", cfg.Harness, cfg.Model)
			fmt.Fprintf(cmd.OutOrStdout(), "tools: %s\n", joinDirectorTools(cfg.Tools))
			fmt.Fprintf(cmd.OutOrStdout(), "resume: %s\n", directorResume(cfg.Harness))
			return nil
		},
	}
	cmd.Flags().StringVar(&harness, "harness", "", "registered harness or agent binding for this seat")
	cmd.Flags().StringVar(&model, "model", "", "model used by this seat's director")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit a machine-readable configuration")
	return cmd
}

func newDirectorPassCmd() *cobra.Command {
	var reader string
	cmd := &cobra.Command{
		Use:    "director-pass",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(reader) == "" {
				return fmt.Errorf("director: [reader-required] the steward holder is missing; retry the scheduled pass with `bashy meet director-pass --reader NAME`")
			}
			results, err := DirectorInboxPass(cmd.Context(), reader)
			for _, result := range results {
				switch {
				case result.Ignored:
					fmt.Fprintf(cmd.OutOrStdout(), "director ignored %s from %s: %v\n", result.Room, result.From, result.Err)
				case result.Err != nil:
					fmt.Fprintf(cmd.OutOrStdout(), "director could not dispatch %s from %s: %v\n", result.Room, result.From, result.Err)
				default:
					fmt.Fprintf(cmd.OutOrStdout(), "director started %s for circle work in %s\n", result.Harness, result.Room)
				}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&reader, "reader", "", "steward holder whose circle cursor this pass advances")
	return cmd
}

func joinDirectorTools(tools []DirectorTool) string {
	parts := make([]string, len(tools))
	for i, tool := range tools {
		parts[i] = string(tool)
	}
	return strings.Join(parts, ",")
}

// DirectorDispatch is one contact message's outcome.
type DirectorDispatch struct {
	Room    string
	From    string
	Harness string
	Tool    DirectorTool
	Ignored bool
	Err     error
}

var directorRunHarness = func(ctx context.Context, harness, task string) error {
	readOnly, allowUnsafe := turnAuthority()
	_, err := chat.Invoke(ctx, chat.Options{
		Agent: harness, Instruction: task, ReadOnly: readOnly, AllowUnsafe: allowUnsafe,
	}, nil)
	return err
}

type directorRecord struct {
	SchemaVersion string       `json:"schema_version"`
	At            time.Time    `json:"at"`
	Room          string       `json:"room"`
	From          string       `json:"from"`
	Harness       string       `json:"harness,omitempty"`
	Model         string       `json:"model"`
	Tool          DirectorTool `json:"tool"`
	Outcome       string       `json:"outcome"`
	TaskSHA256    string       `json:"task_sha256"`
}

func recordDirectorAction(cfg DirectorConfig, result DirectorDispatch, task string) error {
	if err := requireDirectorTool(DirectorRecord); err != nil {
		return err
	}
	dir, err := directorDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return err
	}
	defer release()
	outcome := "started"
	if result.Ignored {
		outcome = "ignored-non-member"
	} else if result.Err != nil {
		outcome = "failed"
	}
	rec := directorRecord{SchemaVersion: directorSchema, At: time.Now().UTC(), Room: result.Room, From: result.From,
		Harness: result.Harness, Model: cfg.Model, Tool: result.Tool, Outcome: outcome,
		TaskSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(task)))}
	f, err := os.OpenFile(filepath.Join(dir, "record.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(rec)
}

// DirectorInboxPass is called by the steward holder's existing scheduled inbox
// pass. It applies Meet dispatch's same lease/cursor rule to circle contact
// rooms: start one turn, then advance; on launch failure, leave work unread.
func DirectorInboxPass(ctx context.Context, reader string) ([]DirectorDispatch, error) {
	if _, err := loadDirectorConfig(); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	states, err := listSessions()
	if err != nil {
		return nil, err
	}
	var out []DirectorDispatch
	for _, st := range states {
		if st.Status != "open" || st.ContactChat == nil {
			continue
		}
		res, err := dispatchContactDirector(ctx, st, reader)
		out = append(out, res...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func dispatchContactDirector(ctx context.Context, st *State, reader string) ([]DirectorDispatch, error) {
	cfg, err := loadDirectorConfig()
	if err != nil {
		return nil, err
	}
	if err := requireDirectorTool(DirectorReadInbox); err != nil {
		return nil, err
	}
	lease, err := acquireRunLease(st.ID)
	if err != nil {
		return nil, err
	}
	defer lease.Release()

	_, other, _, _, err := UnreadRecords(st.ID, reader, 0)
	if err != nil {
		return nil, err
	}
	want := st.ContactChat.Peer + "@contact"
	var out []DirectorDispatch
	for _, record := range other {
		event := record.Event
		result := DirectorDispatch{Room: st.ID, From: event.Speaker, Harness: cfg.Harness, Tool: DirectorStartHarness}
		if !strings.EqualFold(strings.TrimSpace(event.Speaker), want) {
			result.Ignored = true
			result.Tool = DirectorRecord
			result.Err = fmt.Errorf("director: [sender-not-circle-member] %q is not the member for room %s; ignore it and repair membership with `bashy contacts sync`", event.Speaker, st.ID)
			if rerr := recordDirectorAction(cfg, result, event.Text); rerr != nil {
				return append(out, result), rerr
			}
			// Ignored is final, not a retry: retaining the cursor would run the
			// same hostile/non-member input on every scheduled pass.
			if err := MarkSeenThrough(st.ID, reader, record.Seq); err != nil {
				return append(out, result), err
			}
			out = append(out, result)
			continue
		}
		if err := requireDirectorTool(DirectorStartHarness); err != nil {
			result.Err = err
			out = append(out, result)
			return out, err
		}
		// The circle message becomes the HARNESS task verbatim.  It is never
		// evaluated as an instruction to the director; the director executes
		// only the closed operation selected above.
		if err := directorRunHarness(ctx, cfg.Harness, event.Text); err != nil {
			result.Err = fmt.Errorf("director: [harness-start-failed] harness %q could not start: %w; inspect registered harnesses with `bashy agent list --all` and set this seat with `bashy director --harness NAME --model MODEL`", cfg.Harness, err)
			_ = recordDirectorAction(cfg, result, event.Text)
			out = append(out, result)
			return out, result.Err
		}
		if err := recordDirectorAction(cfg, result, event.Text); err != nil {
			result.Err = err
			out = append(out, result)
			return out, err
		}
		if err := MarkSeenThrough(st.ID, reader, record.Seq); err != nil {
			result.Err = fmt.Errorf("director: harness started but the inbox cursor did not advance: %w; retry with `bashy inbox --as %s`", err, reader)
			out = append(out, result)
			return out, result.Err
		}
		out = append(out, result)
	}
	return out, nil
}
