package cligw

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/chat"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

// WarmMode is the transport used to deliver a prompt to a pre-started CLI.
type WarmMode string

const (
	WarmCold            WarmMode = "cold"
	WarmStdinStreamJSON WarmMode = "stdin-stream-json"
	WarmACP             WarmMode = "acp"
	WarmStdin           WarmMode = "stdin"
)

// Outcome is the CLI's terminal verdict.
type Outcome string

const (
	OutcomeOK    Outcome = "ok"
	OutcomeError Outcome = "error"
)

// Usage is token accounting extracted from the tool's terminal event.
// Estimated is true when the CLI did not provide token counts.
type Usage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  int64 `json:"cache_write_tokens,omitempty"`
	OutputTokens      int64 `json:"output_tokens"`
	TotalTokens       int64 `json:"total_tokens"`
	Estimated         bool  `json:"estimated"`
}

// Event is one parsed stdout event. Text contains an assistant text delta (or
// a complete assistant message for tools that do not emit deltas). Raw keeps
// the exact JSON object for consumers that need tool-specific fields.
type Event struct {
	Type string          `json:"type"`
	Text string          `json:"text,omitempty"`
	Done bool            `json:"done,omitempty"`
	Raw  json.RawMessage `json:"raw"`
}

// Result is the terminal result of a one-shot Worker.
type Result struct {
	Text    string          `json:"text"`
	Usage   Usage           `json:"usage"`
	Outcome Outcome         `json:"outcome"`
	Raw     json.RawMessage `json:"raw,omitempty"`
}

// Worker owns one CLI process for one agent and accepts exactly one Do call.
// Warm workers are started by NewWorker before the prompt is known. Cold and
// ACP workers defer their process start until Do.
type Worker struct {
	mu sync.Mutex

	agent  string
	launch agentlaunch.Launch
	tool   fleet.Tool
	mode   WarmMode
	cwd    string

	// effort is the reasoning effort a request asked for when the binding
	// declared none; "" = launch.Effort governs.
	effort string

	// codexCatalog is a codex model catalog without apply_patch, written
	// into cwd by prepareSystemPrompt; empty when codex has no cache to copy.
	codexCatalog string

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  <-chan workerLine
	wait   <-chan error
	stderr *lockedBuffer

	used    bool
	closed  bool
	started time.Time
	cleanup sync.Once
}

type workerLine struct {
	data []byte
	err  error
}

// resolveWorkerSeat resolves agent through the fleet registry into a fresh
// temporary working directory. The caller owns the directory: it must remove
// it when seat setup fails, and hand ownership to the worker or session when
// setup succeeds.
func resolveWorkerSeat(ctx context.Context, agent string) (string, agentlaunch.Launch, fleet.Tool, WarmMode, error) {
	var launch agentlaunch.Launch
	var tool fleet.Tool
	if err := ctx.Err(); err != nil {
		return "", launch, tool, "", err
	}
	cwd, err := os.MkdirTemp("", "cligw-worker-")
	if err != nil {
		return "", launch, tool, "", fmt.Errorf("cligw: create worker directory: %w", err)
	}
	failed := true
	defer func() {
		if failed {
			_ = os.RemoveAll(cwd)
		}
	}()

	opt := agentlaunch.Options{ReadOnly: true, Sandbox: "read-only"}
	launch, err = agentlaunch.Resolve(agent, opt)
	if err != nil {
		return "", launch, tool, "", err
	}
	// Resolve already finalizes the argv. ApplySandbox is intentionally also
	// applied here: cligw's pure-completion boundary remains fail-closed even if
	// a caller replaces the resolver with a host-local profile.
	launch.Args = agentlaunch.ApplySandbox(launch.ToolName, launch.Args, opt)
	// An unpinned tool named by its bare name is resolved here, the way the
	// fleet does, so a door with a service PATH still starts it.
	if launch.ManagedTool == nil && !strings.ContainsRune(launch.Tool, '/') && !strings.ContainsRune(launch.Tool, filepath.Separator) {
		if p := chat.ResolveToolBinary(launch.Tool); p != "" {
			launch.Tool = p
		}
	}
	tool, ok := agentlaunch.NewCatalog().Tool(launch.ToolName)
	if !ok {
		return "", launch, tool, "", fmt.Errorf("cligw: resolved tool %q is not in the fleet catalog", launch.ToolName)
	}
	mode := WarmMode(strings.TrimSpace(tool.CLI.Launch.Warm))
	if mode == "" {
		mode = WarmCold
	}
	switch mode {
	case WarmCold, WarmStdinStreamJSON, WarmACP, WarmStdin:
	default:
		return "", launch, tool, "", fmt.Errorf("cligw: tool %q has unsupported warm mode %q", tool.Name, mode)
	}

	// A declared effort the tool cannot be told is refused here, loudly:
	// silently dropping it would serve a different setting than the binding
	// (and its sticky identity) says.
	if _, err := effortArgs(tool.CLI.Launch, tool.Name, launch.Effort); err != nil {
		return "", launch, tool, "", err
	}

	failed = false
	return cwd, launch, tool, mode, nil
}

// NewWorker resolves agent through the fleet registry and creates a one-shot
// worker in a fresh temporary working directory.
func NewWorker(ctx context.Context, agent string) (*Worker, error) {
	cwd, launch, tool, mode, err := resolveWorkerSeat(ctx, agent)
	if err != nil {
		return nil, err
	}
	w := &Worker{agent: agent, launch: launch, tool: tool, mode: mode, cwd: cwd}
	// ACP is deliberately a cold fallback until the ACP worker transport lands.
	if mode != WarmCold && mode != WarmACP {
		if err := w.prepareSystemPrompt(""); err != nil {
			_ = os.RemoveAll(cwd)
			return nil, err
		}
		if err := w.start(w.argv("", "")); err != nil {
			_ = os.RemoveAll(cwd)
			return nil, err
		}
	}
	return w, nil
}

// Agent reports the fleet agent this worker was resolved for.
func (w *Worker) Agent() string { return w.agent }

// WarmMode reports how this worker receives its prompt.
func (w *Worker) WarmMode() WarmMode { return w.mode }

// StartedAt is zero for a cold worker until Do starts its process.
func (w *Worker) StartedAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.started
}

// Do sends the worker its only prompt, streams parsed events to onEvent, and
// waits for the entire owned process group to terminate.
func (w *Worker) Do(ctx context.Context, prompt string, onEvent func(Event)) (Result, error) {
	return w.DoCompletion(ctx, CompletionPrompt{Prompt: prompt}, onEvent)
}

// DoCompletion sends one completion while preserving a request's system
// messages as native CLI instructions where the tool supports that channel.
func (w *Worker) DoCompletion(ctx context.Context, input CompletionPrompt, onEvent func(Event)) (Result, error) {
	w.mu.Lock()
	if w.used || w.closed {
		w.mu.Unlock()
		return Result{Outcome: OutcomeError}, errors.New("cligw: worker is one-shot and is already dead")
	}
	effective, err := w.checkEffortLocked(input.Effort)
	if err != nil {
		w.mu.Unlock()
		return Result{Outcome: OutcomeError}, err
	}
	w.used = true
	// A warm worker was started at the binding's effort; a request for another
	// is a launch-time setting too, so it relaunches like a system override.
	effortChanged := effective != w.effectiveEffort()
	w.effort = effective
	mode := w.mode
	prompt := input.Prompt
	if completionFramed(w.tool.Name, input) {
		prompt = framedPrompt(w.tool.Name, input)
	} else if !w.nativeSystemPrompt() {
		prompt = inlineSystemPrompt(systemPrompt(input.System), prompt)
	}
	// Native system overrides are launch-time settings. A worker prewarmed with
	// the neutral prompt must be relaunched when this request adds instructions.
	if mode != WarmCold && mode != WarmACP && ((input.System != "" && w.nativeSystemPrompt()) || effortChanged) {
		w.killAndWait(w.cmd, w.wait)
		w.cmd, w.stdin, w.lines, w.wait, w.stderr = nil, nil, nil, nil, nil
		if err := w.prepareSystemPrompt(input.System); err != nil {
			w.mu.Unlock()
			w.removeDir()
			return Result{Outcome: OutcomeError}, err
		}
		if err := w.startLocked(w.argv("", input.System)); err != nil {
			w.mu.Unlock()
			w.removeDir()
			return Result{Outcome: OutcomeError}, err
		}
	}
	if mode == WarmCold || mode == WarmACP {
		if err := w.prepareSystemPrompt(input.System); err != nil {
			w.mu.Unlock()
			w.removeDir()
			return Result{Outcome: OutcomeError}, err
		}
		if err := w.startLocked(w.argv(prompt, input.System)); err != nil {
			w.mu.Unlock()
			w.removeDir()
			return Result{Outcome: OutcomeError}, err
		}
	}
	stdin, lines, wait, cmd := w.stdin, w.lines, w.wait, w.cmd
	w.mu.Unlock()
	defer w.removeDir()

	if mode != WarmCold && mode != WarmACP {
		body, err := w.promptBody(prompt)
		if err != nil {
			w.killAndWait(cmd, wait)
			return Result{Outcome: OutcomeError}, err
		}
		if _, err := stdin.Write(body); err != nil {
			_ = stdin.Close()
			w.killAndWait(cmd, wait)
			return Result{Outcome: OutcomeError}, fmt.Errorf("cligw: deliver prompt to %s: %w", w.agent, err)
		}
	}
	if stdin != nil {
		if err := stdin.Close(); err != nil {
			w.killAndWait(cmd, wait)
			return Result{Outcome: OutcomeError}, fmt.Errorf("cligw: close %s stdin: %w", w.agent, err)
		}
	}

	defer func() {
		if w.stderr != nil {
			tail := w.stderr.String()
			if len(tail) > 16*1024 {
				tail = tail[len(tail)-16*1024:]
			}
			for _, line := range strings.Split(tail, "\n") {
				w.observeLimit(ctx, []byte(line))
			}
		}
	}()
	result := Result{Outcome: OutcomeOK}
	var text strings.Builder
	var waitErr error
	var scanErr error
	var processDone, streamDone bool
	var terminalVerdict fleet.Verdict
	var explicitFailure bool
	var sawTextDelta bool

	for !processDone || !streamDone {
		select {
		case <-ctx.Done():
			killProcessGroup(cmd)
			if !processDone {
				waitErr = <-wait
				processDone = true
			}
			result.Text = text.String()
			result.Usage = estimatedUsage(prompt, result.Text)
			result.Outcome = OutcomeError
			return result, ctx.Err()
		case err, ok := <-wait:
			if ok {
				waitErr = err
			}
			processDone = true
			// A CLI can exit while a descendant keeps stdout open. The worker owns
			// the whole group, so the turn boundary retires those descendants too.
			killProcessGroup(cmd)
			wait = nil
		case line, ok := <-lines:
			if !ok {
				streamDone = true
				lines = nil
				continue
			}
			if line.err != nil {
				scanErr = line.err
				continue
			}
			w.observeLimit(ctx, line.data)
			ev, parsed := parseEvent(line.data, w.tool.CLI.Launch.EventsDone, w.tool.CLI.Launch.Decoder)
			if !parsed {
				if s := strings.TrimSpace(string(line.data)); s != "" {
					ev = Event{Type: "output", Raw: append(json.RawMessage(nil), line.data...)}
					if !w.tool.EventsOnStdout() {
						ev.Text = s
					}
				}
			}
			isTextDelta := claudeTextDelta(ev.Raw)
			if isTextDelta {
				sawTextDelta = true
			} else if sawTextDelta && w.tool.CLI.Launch.Decoder.Kind == "claude-stream-json" && ev.Type == "assistant" {
				// Claude follows partial stream events with a full assistant
				// snapshot. Keep it for terminal metadata, but do not duplicate it.
				ev.Text = ""
			}
			if ev.Text != "" {
				text.WriteString(ev.Text)
			}
			if ev.Done {
				if text.Len() == 0 {
					if final := terminalText(ev.Raw, w.tool.CLI.Launch.Decoder); final != "" {
						text.WriteString(final)
						ev.Text = final
					}
				}
				result.Raw = append(result.Raw[:0], ev.Raw...)
				result.Usage = usageFromEvent(ev.Raw)
				terminalVerdict = w.tool.CLI.Launch.EventsOutcome.Read(ev.Raw)
			}
			if eventFailed(ev) {
				explicitFailure = true
			}
			if onEvent != nil && (parsed || !w.tool.EventsOnStdout()) {
				onEvent(ev)
			}
		}
	}

	result.Text = text.String()
	if result.Usage.InputTokens == 0 && result.Usage.OutputTokens == 0 && result.Usage.TotalTokens == 0 {
		result.Usage = estimatedUsage(prompt, result.Text)
	}
	failed := waitErr != nil || scanErr != nil || explicitFailure
	if w.tool.CLI.Launch.EventsOutcome.Declared() && terminalVerdict != fleet.VerdictSucceeded {
		failed = true
	}
	// Record token use even on failure: the model call happened and its
	// cost is real. runErr carries the failure onto the span.
	if failed {
		result.Outcome = OutcomeError
		err := w.runError(waitErr, scanErr)
		observeGenAIUsage(ctx, w.tool.Name, w.launch.Model, result.Usage, err)
		return result, err
	}
	observeGenAIUsage(ctx, w.tool.Name, w.launch.Model, result.Usage, nil)
	return result, nil
}

// Close retires a worker that was acquired but not used. It is idempotent.
func (w *Worker) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	cmd, wait := w.cmd, w.wait
	w.mu.Unlock()
	if cmd != nil {
		w.killAndWait(cmd, wait)
	}
	w.removeDir()
	return nil
}

func (w *Worker) start(argv []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.startLocked(argv)
}

func (w *Worker) startLocked(argv []string) error {
	if len(argv) == 0 {
		return errors.New("cligw: empty worker argv")
	}
	// A pinned tool is installed on first use; argv[0] is already its path.
	if _, err := agentlaunch.EnsureManaged(context.Background(), w.launch); err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = w.cwd
	launch := w.launch
	if eff := w.effectiveEffort(); eff != launch.Effort {
		launch.Env = append(append([]string(nil), launch.Env...), agentlaunch.EffortEnv(w.tool.Name, eff)...)
	}
	cmd.Env = workerEnv(os.Environ(), launch)
	prepareProcessGroup(cmd)
	// Own both ends of stdout instead of using exec.Cmd.StdoutPipe. Wait closes
	// a StdoutPipe as soon as the child exits, which can race the scanner and
	// discard a fast CLI's final (terminal) event. A direct *os.File keeps Wait
	// out of the read side; closing our parent writer after Start gives the
	// scanner EOF only after the child (and any inherited descendants) close it.
	stdout, stdoutWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("cligw: %s stdout: %w", w.agent, err)
	}
	cmd.Stdout = stdoutWriter
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("cligw: %s stdin: %w", w.agent, err)
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stdoutWriter.Close()
		return fmt.Errorf("cligw: start %s: %w", w.agent, err)
	}
	_ = stdoutWriter.Close()
	linec := make(chan workerLine, 64)
	waitc := make(chan error, 1)
	go func() {
		scanWorkerLines(stdout, linec)
		_ = stdout.Close()
	}()
	go func() {
		waitc <- cmd.Wait()
		close(waitc)
	}()
	w.cmd, w.stdin, w.lines, w.wait, w.stderr = cmd, stdin, linec, waitc, stderr
	w.started = time.Now()
	return nil
}

func scanWorkerLines(r io.Reader, out chan<- workerLine) {
	defer close(out)
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64<<10), 4<<20)
	for s.Scan() {
		out <- workerLine{data: append([]byte(nil), s.Bytes()...)}
	}
	if err := s.Err(); err != nil {
		out <- workerLine{err: err}
	}
}

func (w *Worker) argv(prompt, requestSystem string) []string {
	args := append([]string(nil), w.launch.Args...)
	spec := w.tool.CLI.Launch
	events := w.tool.EventsStdoutArgv()
	effort := w.effortArgs()
	expand := func(tokens []string) []string {
		var out []string
		for _, token := range tokens {
			switch token {
			case "{events}":
				out = append(out, events...)
				continue
			case "{effort_args}":
				out = append(out, effort...)
				continue
			case "{no_track}":
				out = append(out, codexNoTrackConfig()...)
				continue
			case "{tools_off}":
				out = append(out, codexToolsOffConfig()...)
				continue
			case "{cwd}":
				token = w.cwd
			case "{dev_null}":
				token = os.DevNull
			case "{system}":
				token = systemPrompt(requestSystem)
			}
			token = strings.ReplaceAll(token, "{instructions_json}", strconv.Quote(w.codexInstructionsPath()))
			token = strings.ReplaceAll(token, "{catalog_json}", strconv.Quote(w.codexCatalog))
			out = append(out, token)
		}
		return out
	}
	if len(spec.GatewayArgs) == 0 {
		args = insertBeforePromptFlag(args, events)
	}
	for _, step := range spec.GatewayArgs {
		if step.When == "stream" && w.mode != WarmStdinStreamJSON || step.When == "cold" && w.mode == WarmStdinStreamJSON || step.When == "catalog" && w.codexCatalog == "" || step.When == "effort" && len(effort) == 0 {
			continue
		}
		extra := expand(step.Args)
		switch step.Action {
		case "move-first":
			if len(extra) > 0 {
				args = moveArgFirst(args, extra[0])
			}
		case "before-prompt":
			args = insertBeforePromptFlag(args, extra)
		case "after-exec":
			args = insertAfter(args, "exec", extra)
		case "append":
			args = append(args, extra...)
		case "append-missing":
			args = appendMissingSequence(args, extra)
		case "remove":
			if len(extra) > 0 {
				args = removeArg(args, extra[0])
			}
		case "remove-pair":
			if len(extra) > 0 {
				args = removePair(args, extra[0])
			}
		case "short-sandbox":
			args = shortSandbox(args)
		}
	}
	argv := append([]string{w.launch.Tool}, args...)
	if w.mode == WarmCold || w.mode == WarmACP {
		argv = append(argv, prompt)
	}
	return argv
}

func effortArgs(spec fleet.ToolLaunch, tool, effort string) ([]string, error) {
	if effort == "" {
		return nil, nil
	}
	if err := fleet.ValidEffort(effort); err != nil {
		return nil, fmt.Errorf("cligw: %w", err)
	}
	if len(spec.EffortArgs) == 0 {
		if tool == agentlaunch.YcodeToolName || tool == "genie" {
			return nil, nil
		}
		return nil, fmt.Errorf("cligw: reasoning effort %q cannot be applied: tool %q has no known effort flag; unset the effort or encode it in the model id", effort, tool)
	}
	args := make([]string, len(spec.EffortArgs))
	for i, token := range spec.EffortArgs {
		token = strings.ReplaceAll(token, "{effort_json}", strconv.Quote(effort))
		args[i] = strings.ReplaceAll(token, "{effort}", effort)
	}
	return args, nil
}

// EffortError is a request-side effort the worker cannot serve: the door
// answers it with HTTP 400, never a silent drop.
type EffortError struct{ Msg string }

func (e *EffortError) Error() string { return e.Msg }

// effectiveEffort is the effort this worker runs at: the request's when it
// asked for one, else the binding's.
func (w *Worker) effectiveEffort() string {
	if w.effort != "" {
		return w.effort
	}
	return w.launch.Effort
}

// CheckEffort reports whether the worker can serve a request that asks for
// requested ("" = no ask): the same per-tool rules as the binding's own
// effort, and a request cannot contradict a declared one (the sticky identity
// froze it).
func (w *Worker) CheckEffort(requested string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.checkEffortLocked(requested)
	return err
}

func (w *Worker) checkEffortLocked(requested string) (string, error) {
	if requested == "" {
		return w.effectiveEffort(), nil
	}
	if declared := w.launch.Effort; declared != "" && declared != requested {
		return "", &EffortError{Msg: fmt.Sprintf("cligw: the request asks for reasoning effort %q but the binding declares %q and its sticky identity is frozen; ask for %q or use a binding declared at %q", requested, declared, declared, requested)}
	}
	if _, err := effortArgs(w.tool.CLI.Launch, w.tool.Name, requested); err != nil {
		return "", &EffortError{Msg: err.Error()}
	}
	return requested, nil
}

func (w *Worker) effortArgs() []string {
	args, _ := effortArgs(w.tool.CLI.Launch, w.tool.Name, w.effectiveEffort()) // validated in checkEffortLocked / NewWorker
	return args
}

func systemPrompt(request string) string {
	if strings.TrimSpace(request) == "" {
		return neutralSystemPrompt
	}
	return neutralSystemPrompt + "\n\n" + request
}

func (w *Worker) nativeSystemPrompt() bool {
	return w.tool.CLI.Launch.NativeSystemPrompt
}

func (w *Worker) codexInstructionsPath() string {
	return filepath.Join(w.cwd, "instructions.md")
}

// codexToolsOffConfig turns off the tools codex exec still offers once shell,
// apps, browser and computer use are disabled. Every tool call — even one the
// read-only sandbox rejects — is another sampling request that resends the
// whole prompt, and turn.completed reports the thread's running total, so one
// door call was billed as N model turns (Sprint 317: 173k-836k prompt tokens
// in multiples of the ~6.7k base). Written as -c keys, not --disable: an
// unknown --disable name is fatal on an older codex, an unknown key is a
// warning. apply_patch has no switch; see writeCodexCatalog.
// codexNoTrackConfig pins the vendor-telemetry switches env cannot express
// (codex 0.162.0): the startup update check and the otel exporter (statsig),
// so an operator config.toml cannot re-enable them.
func codexNoTrackConfig() []string {
	return []string{"-c", "check_for_update_on_startup=false", "-c", "otel.exporter=none"}
}

func codexToolsOffConfig() []string {
	var args []string
	for _, feature := range []string{"goals", "image_generation", "view_image", "tool_suggest", "skill_search",
		"multi_agent", "sleep_tool", "unified_exec", "plugins"} {
		args = append(args, "-c", "features."+feature+"=false")
	}
	return append(args,
		"-c", "tools.experimental_request_user_input.enabled=false",
		// The sandbox and cwd descriptions invite file edits the bare model
		// cannot make.
		"-c", "include_environment_context=false",
		"-c", "include_permissions_instructions=false",
		"-c", "include_apps_instructions=false",
		"-c", "include_collaboration_mode_instructions=false")
}

// writeCodexCatalog copies codex's own model cache ($CODEX_HOME, default
// ~/.codex, models_cache.json) into dir with apply_patch_tool_type cleared on
// every model: codex registers apply_patch whenever the model metadata names
// a patch tool type, and model_catalog_json is the only override. No cache
// means no catalog (codex keeps apply_patch), not an error.
func writeCodexCatalog(dir string) (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", nil
		}
		home = filepath.Join(userHome, ".codex")
	}
	raw, err := os.ReadFile(filepath.Join(home, "models_cache.json"))
	if err != nil {
		return "", nil
	}
	var cache struct {
		Models []map[string]any `json:"models"`
	}
	if json.Unmarshal(raw, &cache) != nil || len(cache.Models) == 0 {
		return "", nil
	}
	for _, m := range cache.Models {
		m["apply_patch_tool_type"] = nil
	}
	out, err := json.Marshal(map[string]any{"models": cache.Models})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return "", fmt.Errorf("cligw: write codex model catalog: %w", err)
	}
	return path, nil
}

func (w *Worker) prepareSystemPrompt(request string) error {
	if !w.tool.CLI.Launch.InstructionsFile {
		return nil
	}
	if err := os.WriteFile(w.codexInstructionsPath(), []byte(systemPrompt(request)+"\n"), 0o600); err != nil {
		return fmt.Errorf("cligw: write codex system prompt: %w", err)
	}
	if w.codexCatalog == "" {
		catalog, err := writeCodexCatalog(w.cwd)
		if err != nil {
			return err
		}
		w.codexCatalog = catalog
	}
	return nil
}

func (w *Worker) promptBody(prompt string) ([]byte, error) {
	switch w.mode {
	case WarmStdin:
		return []byte(prompt), nil
	case WarmStdinStreamJSON:
		return stdinMessage(w.tool.CLI.Launch.StdinFormat, prompt)
	default:
		return nil, nil
	}
}

func parseEvent(line []byte, done fleet.EventsDone, decoder ...fleet.ToolDecoder) (Event, bool) {
	var obj map[string]any
	if err := json.Unmarshal(line, &obj); err != nil {
		return Event{}, false
	}
	typ, _ := obj["type"].(string)
	if typ == "" {
		typ, _ = obj["event"].(string)
	}
	if typ == "" {
		typ, _ = obj["payload_type"].(string)
	}
	ev := Event{Type: typ, Raw: append(json.RawMessage(nil), line...), Done: done.Match(line)}
	ev.Text = eventText(obj, decoder...)
	return ev, true
}

func eventText(obj map[string]any, decoder ...fleet.ToolDecoder) string {
	if len(decoder) > 0 && decoder[0].Kind != "" {
		return selectedText(obj, decoder[0])
	}
	// Agy emits text deltas inside step_update, including the final DONE
	// update. Tool info and thinking steps are deliberately not answer text.
	if stringValue(obj["event"]) == "step_update" && stringValue(nested(obj, "step_update", "step_type")) == "agent_response" {
		return stringValue(nested(obj, "step_update", "text_delta"))
	}
	// Muse Code (`exec --json`, MSP records): the kind is the top-level
	// payload_type and the answer streams as run.output.delta payload.text.
	// The terminal record repeats the whole answer; see terminalText.
	if stringValue(obj["payload_type"]) == "run.output.delta" {
		if payload, ok := obj["payload"].(map[string]any); ok {
			return stringValue(payload["text"])
		}
	}
	if typ, _ := obj["type"].(string); typ == "item.completed" {
		if item, ok := obj["item"].(map[string]any); ok {
			if kind, _ := item["type"].(string); kind == "agent_message" {
				return stringValue(item["text"])
			}
		}
	}
	if typ, _ := obj["type"].(string); typ == "stream_event" {
		if event, ok := obj["event"].(map[string]any); ok {
			if stringValue(event["type"]) == "content_block_delta" {
				if delta, ok := event["delta"].(map[string]any); ok && stringValue(delta["type"]) == "text_delta" {
					return stringValue(delta["text"])
				}
			}
		}
	}
	if msg, ok := obj["message"].(map[string]any); ok && stringValue(obj["type"]) == "assistant" {
		switch content := msg["content"].(type) {
		case string:
			return content
		case []any:
			var b strings.Builder
			for _, part := range content {
				if m, ok := part.(map[string]any); ok && stringValue(m["type"]) == "text" {
					b.WriteString(stringValue(m["text"]))
				}
			}
			return b.String()
		}
	}
	if delta, ok := obj["delta"].(map[string]any); ok {
		return stringValue(delta["text"])
	}
	if typ, _ := obj["type"].(string); typ == "text" {
		return stringValue(obj["text"])
	}
	return ""
}

func selectedText(obj map[string]any, d fleet.ToolDecoder) string {
	switch d.Kind {
	case "agy-steps":
		if stringValue(obj["event"]) != "step_update" || stringValue(nested(obj, "step_update", "step_type")) != "agent_response" {
			return ""
		}
	case "muse-run":
		if stringValue(obj["payload_type"]) != "run.output.delta" {
			return ""
		}
	case "claude-stream-json":
		if stringValue(obj["type"]) == "assistant" {
			return eventText(obj)
		}
		if !claudeTextDeltaJSON(obj) {
			return ""
		}
	case "copilot-jsonl":
		// Only complete assistant messages carry answer text. Deltas repeat it.
		if stringValue(obj["type"]) != "assistant.message" {
			return ""
		}
	case "codex-jsonl":
		if stringValue(obj["type"]) != "item.completed" || stringValue(nested(obj, "item", "type")) != "agent_message" {
			return ""
		}
	default:
		return ""
	}
	return jsonStringPath(obj, d.TextPath)
}

func selectedFinal(obj map[string]any, d fleet.ToolDecoder) string {
	switch d.Kind {
	case "agy-steps":
		if stringValue(obj["event"]) != "result" {
			return ""
		}
	case "muse-run":
		if !strings.HasPrefix(stringValue(obj["payload_type"]), "run.terminal.") {
			return ""
		}
	case "claude-stream-json":
		if stringValue(obj["type"]) != "result" {
			return ""
		}
	default:
		return ""
	}
	return jsonStringPath(obj, d.FinalPath)
}

func jsonStringPath(obj map[string]any, path string) string {
	var v any = obj
	for _, key := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[key]
	}
	return stringValue(v)
}

func claudeTextDeltaJSON(obj map[string]any) bool {
	return stringValue(obj["type"]) == "stream_event" && stringValue(nested(obj, "event", "type")) == "content_block_delta" && stringValue(nested(obj, "event", "delta", "type")) == "text_delta"
}

// terminalText supplies a complete answer only when no text was streamed.
// Terminal snapshots must never be appended to an already streamed answer.
func terminalText(raw []byte, decoder ...fleet.ToolDecoder) string {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	if len(decoder) > 0 && decoder[0].Kind != "" {
		return selectedFinal(obj, decoder[0])
	}
	switch {
	case stringValue(obj["type"]) == "result":
		return stringValue(obj["result"])
	case stringValue(obj["event"]) == "result":
		return stringValue(nested(obj, "result", "response"))
	case strings.HasPrefix(stringValue(obj["payload_type"]), "run.terminal."):
		return stringValue(nested(obj, "payload", "text"))
	}
	return ""
}

func claudeTextDelta(raw []byte) bool {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || stringValue(obj["type"]) != "stream_event" {
		return false
	}
	event, _ := obj["event"].(map[string]any)
	delta, _ := event["delta"].(map[string]any)
	return stringValue(event["type"]) == "content_block_delta" && stringValue(delta["type"]) == "text_delta"
}

func eventFailed(ev Event) bool {
	switch ev.Type {
	case "turn.failed", "error", "failed":
		return true
	}
	return false
}

func usageFromEvent(raw []byte) Usage {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return Usage{}
	}
	for _, source := range []struct {
		usage        any
		fromResponse bool
	}{
		{usage: obj["usage"]},
		{usage: nested(obj, "result", "usage")},
		{usage: obj["token_usage"]},
		{usage: nested(obj, "response", "usage"), fromResponse: true},
	} {
		m, ok := source.usage.(map[string]any)
		if !ok {
			continue
		}
		u := Usage{
			InputTokens:       number(m, "input_tokens", "prompt_tokens", "input"),
			CachedInputTokens: number(m, "cached_input_tokens", "cache_read_input_tokens", "cache_read_tokens"),
			CacheWriteTokens:  number(m, "cache_creation_input_tokens"),
			OutputTokens:      number(m, "output_tokens", "completion_tokens", "output"),
			TotalTokens:       number(m, "total_tokens", "total"),
		}
		if details, ok := m["prompt_tokens_details"].(map[string]any); ok {
			u.CachedInputTokens = number(details, "cached_tokens")
		}
		// Anthropic counts cache reads and cache writes apart from
		// input_tokens; OpenAI's input_tokens already includes its cached
		// part. InputTokens is always the whole prompt, so prompt_tokens means
		// the same for every seat (cost per solve compares across vendors).
		// Ycode's response.usage already includes cached tokens in its prompt count.
		if _, anthropic := m["cache_read_input_tokens"]; !source.fromResponse && (anthropic || m["cache_creation_input_tokens"] != nil) {
			u.InputTokens += number(m, "cache_read_input_tokens") + number(m, "cache_creation_input_tokens")
			u.TotalTokens = 0
		}
		if u.TotalTokens == 0 {
			u.TotalTokens = u.InputTokens + u.OutputTokens
		}
		if u.InputTokens != 0 || u.OutputTokens != 0 || u.TotalTokens != 0 {
			return u
		}
	}
	return Usage{}
}

func estimatedUsage(prompt, answer string) Usage {
	input := estimateTokens(prompt)
	output := estimateTokens(answer)
	return Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output, Estimated: true}
}

func estimateTokens(s string) int64 {
	if s == "" {
		return 0
	}
	n := int64(len([]rune(s))+3) / 4
	if n < 1 {
		return 1
	}
	return n
}

func nested(m map[string]any, keys ...string) any {
	var v any = m
	for _, key := range keys {
		next, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = next[key]
	}
	return v
}

func number(m map[string]any, keys ...string) int64 {
	for _, key := range keys {
		if n, ok := m[key].(float64); ok {
			return int64(n)
		}
	}
	return 0
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

func insertBeforePromptFlag(args, extra []string) []string {
	if len(extra) == 0 {
		return args
	}
	for _, seq := range [][]string{extra} {
		if containsSequence(args, seq) {
			return args
		}
	}
	for i := len(args) - 1; i >= 0; i-- {
		if args[i] == "-p" || args[i] == "--message" {
			out := append([]string(nil), args[:i]...)
			out = append(out, extra...)
			return append(out, args[i:]...)
		}
	}
	return append(args, extra...)
}

func appendMissingSequence(args, extra []string) []string {
	if len(extra) == 0 || containsSequence(args, extra) {
		return args
	}
	return append(args, extra...)
}

func containsSequence(args, seq []string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		match := true
		for j := range seq {
			if args[i+j] != seq[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func removeArg(args []string, target string) []string {
	out := args[:0]
	for _, arg := range args {
		if arg != target {
			out = append(out, arg)
		}
	}
	return out
}

func removePair(args []string, flag string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func moveArgFirst(args []string, target string) []string {
	for i, arg := range args {
		if arg == target {
			out := []string{target}
			out = append(out, args[:i]...)
			return append(out, args[i+1:]...)
		}
	}
	return args
}

func insertAfter(args []string, target string, extra []string) []string {
	if len(extra) == 0 || containsSequence(args, extra) {
		return args
	}
	for i, arg := range args {
		if arg == target {
			out := append([]string(nil), args[:i+1]...)
			out = append(out, extra...)
			return append(out, args[i+1:]...)
		}
	}
	return append(args, extra...)
}

func shortSandbox(args []string) []string {
	out := append([]string(nil), args...)
	for i := 0; i < len(out); i++ {
		if out[i] == "--sandbox" {
			out[i] = "-s"
		}
	}
	return out
}

func (w *Worker) killAndWait(cmd *exec.Cmd, wait <-chan error) {
	if cmd == nil {
		return
	}
	killProcessGroup(cmd)
	if wait != nil {
		<-wait
	}
}

func (w *Worker) runError(waitErr, scanErr error) error {
	parts := []error{waitErr, scanErr}
	// Provider stderr can echo prompts, replies, credentials, or tool input.
	// Keep diagnostics structural: these errors reach HTTP headers and logs.
	err := errors.Join(parts...)
	if err == nil {
		err = errors.New("CLI reported an error outcome")
	}
	err = fmt.Errorf("cligw: %s: %w", w.agent, err)
	// The provider's verdict (invalid key, dry balance, signed-out login)
	// hides in stderr behind the bare exit status. Carry its
	// classification so Serve can fail fast instead of retrying a dead
	// key — or, for a subscription login, ask for the one-time sign-in.
	// Only stderr is classified: the model's answer text may legitimately
	// discuss signing in and must never read as the worker signing out.
	return wrapWorkerError(err, w.tool, w.agent, w.stderrTail())
}

// stderrTail returns the tool's captured stderr for classification. It is
// only read after the process exited, and it never leaves this package in
// raw form: only its upstream classification travels on the error.
func (w *Worker) stderrTail() string {
	if w.stderr == nil {
		return ""
	}
	return w.stderr.String()
}

func (w *Worker) removeDir() {
	w.cleanup.Do(func() { _ = os.RemoveAll(w.cwd) })
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// workerEnv is a CLI worker's environment: the credential firewall first (the
// door's own environment may hold vendor API keys — a seat must run on its
// CLI's own login, the subscription, never bill a key it happened to
// inherit), then only the credentials the launch contract names, then the
// principal. The same order weave and chat use for the same CLIs.
func workerEnv(parent []string, l agentlaunch.Launch) []string {
	// The binding's credential contract (preserved names and key_env/
	// credential_env aliases), projected exactly as delegate, chat and weave
	// project it; nothing else of the door's environment reaches the seat.
	// The seat is another session: the door's own name does not pass to it.
	base := agentlaunch.ApplyLaunchEnv(agentlaunch.WithoutStarterName(parent), l)
	env := secrets.WorkerEnv(l.Nick, base, parent, l.WorkerCredentialNames(), l.CredentialEnvAliases, os.Stderr)
	return agentlaunch.PrincipalEnv(env, l)
}
