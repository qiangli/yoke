package browsercmd

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	goruntime "runtime"
	"strings"
	"syscall"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/browser/live"
)

// browserHub runs the live-mode WebSocket hub and blocks until the
// process is signalled. The already-installed Chrome extension connects
// to ws://127.0.0.1:<port>/ws; subsequent `bashy browser --mode live
// <action>` calls (or POSTs to /dispatch) drive the connected tab.
func browserHub(rc *tool.RunContext, ctx context.Context, args []string, livePort int, asJSON bool) int {
	if len(args) > 0 {
		switch args[0] {
		case "pause", "resume", "status":
			return browserHubGate(rc, ctx, args[0], livePort, asJSON)
		}
	}
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(rc.Err)
	// The global --live-port is the hub port: the top-level parser takes
	// GNU-interspersed flags, so `hub --port N` never reaches this flag set
	// (S563 F18). --port stays for `hub -- --port N`.
	port := fs.Int("port", livePort, "loopback port the extension connects to (default: --live-port)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	// The hub is the ONE subcommand that legitimately logs: it is a
	// long-running foreground process and its diagnostics are the
	// point. Every other invocation leaves the sink discarding, so a
	// one-shot `browser --json …` writes exactly one JSON document to
	// stdout and nothing anywhere else.
	live.SetLogger(live.NewWriterLogger(rc.Err))
	defer live.SetLogger(nil)

	svc := live.New(*port)
	if err := svc.EnsureReady(ctx); err != nil {
		fmt.Fprintf(rc.Err, "browser hub: %v\n", err)
		return 1
	}
	fmt.Fprintf(rc.Out, "live hub listening on 127.0.0.1:%d — connect the extension's popup on your target tab.\n", *port)
	fmt.Fprintf(rc.Out, "drive it with: bashy browser --mode live <navigate|eval|cookies-get|...>\n")

	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-sigCtx.Done()
	_ = svc.Close()
	fmt.Fprintln(rc.Out, "live hub stopped.")
	return 0
}

// setupHooks are the desktop side effects of `setup live`, swappable so
// tests never launch Chrome or touch the clipboard.
type setupHooks struct {
	openExtensions func() error                                // open chrome://extensions in Chrome
	openURL        func(url string) error                      // open a web page in Chrome
	openBeside     func(port int, path string) (string, error) // serve a sheet via the hub, open it beside the form
	reveal         func(dir string) error                      // show the folder in Finder/Explorer
	copyText       func(text string) error                     // put the path on the clipboard
}

var hooks = setupHooks{
	openExtensions: func() error { return openInChrome("chrome://extensions") },
	openURL:        openInChrome,
	openBeside:     openSheetBeside,
	reveal:         revealFolder,
	copyText:       copyToClipboard,
}

// browserSetup handles `bashy browser setup live` — extract the embedded
// extension and walk the human through the one-time Load unpacked step:
// Chrome opens on chrome://extensions, the folder opens beside it for
// drag-and-drop, and its path is on the clipboard for the file picker.
// After that the extension reconnects and upgrades itself (the hub
// refreshes the folder and asks it to reload). --no-open skips the
// desktop actions (headless hosts, scripts).
func browserSetup(rc *tool.RunContext, args []string, asJSON, noOpen, unpacked bool) int {
	mode := "live"
	if len(args) > 0 {
		mode = args[0]
	}
	switch mode {
	case "live":
		if store := live.ChromeWebStoreURL; store != "" && !unpacked {
			fmt.Fprintf(rc.Out, "install bashy live from the Chrome Web Store: %s\n", store)
			if !noOpen && hooks.openURL(store) == nil {
				fmt.Fprintln(rc.Out, "(opened the store page)")
			}
			fmt.Fprintln(rc.Out, "one-time, in Chrome:")
			fmt.Fprintln(rc.Out, "  1. Add to Chrome (Edge: allow extensions from other stores first)")
			fmt.Fprintln(rc.Out, "  2. nothing more: the extension connects by itself (its popup has Disconnect, and Connect this tab to pick a tab by hand)")
			fmt.Fprintln(rc.Out, "then: bashy browser hub. The store keeps it current.")
			fmt.Fprintln(rc.Out, "(developing the extension? `bashy browser setup live --unpacked` loads this binary's copy)")
			return 0
		}
		dst := live.DefaultExtractDir()
		if len(args) > 1 {
			dst = args[1]
		}
		abs, err := live.ExtractExtension(dst)
		if err != nil {
			fmt.Fprintf(rc.Err, "browser setup live: %v\n", err)
			return 1
		}
		fmt.Fprintf(rc.Out, "extension v%s extracted to: %s\n", live.EmbeddedVersion(), abs)
		var did []string
		if !noOpen {
			if hooks.openExtensions() == nil {
				did = append(did, "opened chrome://extensions")
			}
			if hooks.reveal(abs) == nil {
				did = append(did, "opened the folder")
			}
			if hooks.copyText(abs) == nil {
				did = append(did, "copied its path")
			}
		}
		if len(did) > 0 {
			fmt.Fprintf(rc.Out, "(%s)\n", strings.Join(did, ", "))
		}
		fmt.Fprintln(rc.Out, "one-time, in Chrome:")
		fmt.Fprintln(rc.Out, "  1. chrome://extensions → turn on Developer mode (top right)")
		fmt.Fprintln(rc.Out, "  2. drag the folder onto that page — or Load unpacked and paste the path")
		fmt.Fprintln(rc.Out, "  3. nothing more: the extension connects by itself (its popup has Disconnect, and Connect this tab to pick a tab by hand)")
		fmt.Fprintln(rc.Out, "then: bashy browser hub. Already installed? Nothing to do — the extension")
		fmt.Fprintln(rc.Out, "reconnects by itself and the hub reloads it onto these files.")
		return 0
	case "probe":
		fmt.Fprintln(rc.Out, "probe needs no setup — the first action starts a persistent headless browser; `browser --mode probe stop` ends it.")
		return 0
	case "solo":
		fmt.Fprintln(rc.Out, "solo needs no setup — Chrome, Chromium, or Edge is auto-detected; otherwise a pinned headless shell is provisioned.")
		return 0
	default:
		fmt.Fprintf(rc.Err, "browser setup: unknown mode %q (live|probe|solo)\n", mode)
		return 2
	}
}

func openInChrome(url string) error {
	switch goruntime.GOOS {
	case "darwin":
		return exec.Command("open", "-a", "Google Chrome", url).Run()
	case "windows":
		return exec.Command("cmd", "/c", "start", "", "chrome", url).Run()
	default:
		for _, c := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(c); err == nil {
				return exec.Command(p, url).Start()
			}
		}
		return fmt.Errorf("no Chrome found")
	}
}

func revealFolder(dir string) error {
	switch goruntime.GOOS {
	case "darwin":
		return exec.Command("open", dir).Run()
	case "windows":
		_ = exec.Command("explorer", dir).Run() // explorer exits 1 on success
		return nil
	default:
		return exec.Command("xdg-open", dir).Start()
	}
}

func copyToClipboard(text string) error {
	var cmd *exec.Cmd
	switch goruntime.GOOS {
	case "darwin":
		cmd = exec.Command("pbcopy")
	case "windows":
		cmd = exec.Command("clip")
	default:
		if _, err := exec.LookPath("wl-copy"); err == nil {
			cmd = exec.Command("wl-copy")
		} else {
			cmd = exec.Command("xclip", "-selection", "clipboard")
		}
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

// browserHubGate handles `bashy browser hub pause|resume|status`: the hub's
// logical on/off gate. The hub process keeps running (outpost's browser-hub
// service or a terminal `bashy browser hub`); paused, it refuses the
// extension, agent calls and copy sheets. An agent may resume it when a task
// needs the browser; the change is logged by the hub. With no hub running
// the state is recorded and the next hub on that port starts with it.
func browserHubGate(rc *tool.RunContext, ctx context.Context, verb string, port int, asJSON bool) int {
	by := strings.TrimSpace(os.Getenv("BASHY_AGENT"))
	if by == "" {
		by = "cli"
	}
	var g live.GateState
	var err error
	running := true
	switch verb {
	case "status":
		g, err = live.GateStatus(ctx, port)
		if err != nil {
			running = false
			g, err = live.ReadGate(port), nil
		}
	default:
		g, err = live.SetGate(ctx, port, verb == "pause", by)
		if err != nil && strings.HasPrefix(err.Error(), "no live hub") {
			running = false
			g, err = live.WriteGate(port, verb == "pause", by)
		}
	}
	if err != nil {
		fmt.Fprintf(rc.Err, "browser hub %s: %v\n", verb, err)
		return 1
	}
	state := "on"
	if g.Paused {
		state = "paused"
	}
	// The browser profiles this hub proxies, so an agent can name one.
	profiles, _ := live.HubProfiles(ctx, port)
	if asJSON {
		return writeJSON(rc, map[string]any{"port": port, "state": state, "paused": g.Paused, "by": g.By, "at": g.At, "hub_running": running, "profiles": profiles})
	}
	defer func() {
		for _, p := range profiles {
			st := "connected"
			if !p.Connected {
				st = "not connected"
			}
			if p.Default && len(profiles) > 1 {
				st += ", reached when no profile is named"
			}
			fmt.Fprintf(rc.Out, "  %s profile %d: %s — bashy browser --mode live %s tabs\n", p.Browser, p.Profile, st, live.Target{Browser: p.Browser, Profile: p.Profile}.Flags())
		}
	}()
	fmt.Fprintf(rc.Out, "browser hub on 127.0.0.1:%d: %s", port, state)
	if g.By != "" {
		fmt.Fprintf(rc.Out, " (set by %s)", g.By)
	}
	fmt.Fprintln(rc.Out)
	if !running {
		fmt.Fprintln(rc.Out, "(no hub running; the next hub on this port starts in this state)")
	}
	return 0
}
