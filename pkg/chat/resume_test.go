//go:build !windows

package chat

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/teamrun"
)

const savedThread = "12345678-1234-4567-8888-123456789abc"

// Run as the fixture CLI under a real PTY. The tool chooses the thread,
// independently of the requested ID. Only a command inside it reports one.
func TestStewardResumeProcess(t *testing.T) {
	if os.Getenv("YOKE_STEWARD_FIXTURE") == "" {
		return
	}
	fmt.Println("ready")
	trace := os.Getenv("YOKE_STEWARD_FIXTURE")
	record := func(s string) {
		f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, s)
		f.Close()
	}
	record(strings.Join(os.Args[1:], " "))
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		line := scan.Text()
		record(line)
		if strings.Contains(line, "bashy team status") {
			if os.Getenv("CODEX_THREAD_ID") != "" {
				t.Fatal("inherited caller thread")
			}
			os.Setenv("CODEX_THREAD_ID", os.Getenv("YOKE_REPORTED_THREAD"))
			teamrun.NoteConversation(os.Getenv)
			fmt.Println("waiting")
		}
		if strings.Contains(line, "/quit") || strings.Contains(line, "/exit") {
			return
		}
	}
}

func TestStewardResumeProof(t *testing.T) {
	for _, name := range []string{"matching", "different", "missing"} {
		t.Run(name, func(t *testing.T) {
			cat := isolateChatCommandTest(t)
			t.Setenv("BASHY_HOME", shortTempDir(t))
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("YOKE_STEWARD_FIXTURE", trace)
			t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
			t.Setenv("BASHY_ACP", "0")
			t.Setenv("CODEX_THREAD_ID", savedThread)
			t.Setenv("YOKE_REPORTED_THREAD", map[string]string{"matching": savedThread, "different": "aaaaaaaa-1234-4567-8888-123456789abc"}[name])
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			if err := cat.SaveTool(fleet.Tool{Name: "codex", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: exe, Launch: fleet.ToolLaunch{Exec: "codex {prompt}", SteerExec: "codex -test.run=^TestStewardResumeProcess$ --"}}}); err != nil {
				t.Fatal(err)
			}
			timeout := 24 * time.Second
			if name == "missing" {
				timeout = 6 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			s, err := Start(ctx, "codex", SessionOptions{Mode: "steward", Catalog: cat, Cwd: t.TempDir(), Prompt: "HANDOFF-TASK", ResumeConversation: savedThread})
			if err == nil {
				defer s.Close()
			}
			if name == "matching" && err == nil {
				for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					b, _ := os.ReadFile(trace)
					if strings.Contains(string(b), "HANDOFF-TASK") {
						break
					}
				}
			}
			b, _ := os.ReadFile(trace)
			text := string(b)
			t.Logf("result %v, PTY %q", err, text)
			if name != "matching" {
				if entries, e := teamrun.Tracked(); e != nil || len(entries) != 0 {
					t.Fatalf("refused restore became a crash candidate: %v %v", entries, e)
				}
			}
			if !strings.Contains(text, "resume "+savedThread) || !strings.Contains(text, "bashy team status") || strings.Contains(text, "/resume") {
				t.Fatal("missing native launch or probe")
			}
			if (err == nil) != (name == "matching") || strings.Contains(text, "HANDOFF-TASK") != (name == "matching") {
				t.Fatal("unverified handoff or missing task")
			}
		})
	}
}
