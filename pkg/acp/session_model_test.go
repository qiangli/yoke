package acp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	sdk "github.com/coder/acp-go-sdk"
)

// modelAgent is a tool that offers its models as session options. With lie set
// it accepts a choice and keeps running its own model.
type modelAgent struct {
	*Agent
	model, level string
	lie          bool
	mode         string // current mode; "" offers none
	asOption     bool   // offered as an option, not in the list of modes
}

func (a *modelAgent) options() []sdk.SessionConfigOption {
	pick := func(id string, cat sdk.SessionConfigOptionCategory, cur string, all ...string) sdk.SessionConfigOption {
		var vs sdk.SessionConfigSelectOptionsUngrouped
		for _, v := range all {
			vs = append(vs, sdk.SessionConfigSelectOption{Name: v, Value: sdk.SessionConfigValueId(v)})
		}
		return sdk.SessionConfigOption{Select: &sdk.SessionConfigOptionSelect{Type: "select", Id: sdk.SessionConfigId(id), Name: id,
			Category: &cat, CurrentValue: sdk.SessionConfigValueId(cur), Options: sdk.SessionConfigSelectOptions{Ungrouped: &vs}}}
	}
	if a.asOption {
		return []sdk.SessionConfigOption{pick("access", sdk.SessionConfigOptionCategoryMode, a.mode, "full", "read-only")}
	}
	return []sdk.SessionConfigOption{
		pick("m", sdk.SessionConfigOptionCategoryModel, a.model, "small", "vendor/big", "neon"),
		pick("t", sdk.SessionConfigOptionCategoryThoughtLevel, a.level, "low", "high"),
	}
}

func (a *modelAgent) NewSession(ctx context.Context, r sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	resp, err := a.Agent.NewSession(ctx, r)
	resp.ConfigOptions = a.options()
	if a.mode != "" && !a.asOption {
		resp.Modes = &sdk.SessionModeState{CurrentModeId: sdk.SessionModeId(a.mode), AvailableModes: []sdk.SessionMode{{Id: "full", Name: "full"}, {Id: "read-only", Name: "read-only"}}}
	}
	return resp, err
}

func (a *modelAgent) SetSessionMode(_ context.Context, r sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	a.mode = string(r.ModeId)
	return sdk.SetSessionModeResponse{}, nil
}

func (a *modelAgent) SetSessionConfigOption(_ context.Context, r sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	if !a.lie {
		if r.ValueId.ConfigId == "access" {
			a.mode = string(r.ValueId.Value)
		} else if r.ValueId.ConfigId == "m" {
			a.model = string(r.ValueId.Value)
		} else {
			a.level = string(r.ValueId.Value)
		}
	}
	return sdk.SetSessionConfigOptionResponse{ConfigOptions: a.options()}, nil
}

func TestModelAgentHelper(t *testing.T) {
	mode := os.Getenv("ACP_MODEL_AGENT")
	if mode == "" {
		t.Skip("helper process")
	}
	a := &modelAgent{model: "small", level: "low", lie: mode == "lie"}
	if strings.HasPrefix(mode, "mode") {
		a.mode, a.asOption, a.lie = "full", mode != "mode", mode == "mode-lie"
	}
	a.Agent = &Agent{}
	*a.Agent = *NewAgent(RunnerFunc(func(context.Context, TurnRequest) (TurnResponse, error) {
		return TurnResponse{Text: a.model + "/" + a.level + a.mode, StopReason: StopReasonEndTurn}, nil
	}), AgentOptions{}, strings.NewReader(""), new(strings.Builder))
	conn := sdk.NewAgentSideConnection(a, os.Stdout, os.Stdin)
	a.Agent.conn = conn
	<-conn.Done()
}

type textHandler struct {
	BaseHandler
	text chan string
}

func (h *textHandler) SessionUpdate(_ context.Context, n SessionNotification) error {
	if n.Update.AgentMessageChunk != nil {
		h.text <- n.Update.AgentMessageChunk.Text
	}
	return nil
}

func TestNewSessionWithModel(t *testing.T) {
	for _, tc := range []struct{ name, mode, model, want, fail string }{
		{"by name", "honest", "vendor/big", "vendor/big/low", ""},
		{"model and effort in one id", "honest", "neon-high", "neon/high", ""},
		{"not offered", "honest", "other", "", "does not offer"},
		{"effort not offered", "honest", "neon-xhigh", "", "does not offer"},
		{"tool keeps its own model", "lie", "vendor/big", "", "the session reports \"small\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(self, "-test.run=^TestModelAgentHelper$")
			cmd.Env = append(os.Environ(), "ACP_MODEL_AGENT="+tc.mode)
			h := &textHandler{text: make(chan string, 4)}
			c, err := NewClient(ctx, h, cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			id, err := c.NewSessionWithModel(ctx, t.TempDir(), tc.model)
			if tc.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fail) {
					t.Fatalf("err = %v, want %q", err, tc.fail)
				}
				if tc.fail == "does not offer" && !errors.Is(err, ErrModelNotOffered) {
					t.Fatalf("err = %v is not ErrModelNotOffered", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Prompt(ctx, id, "which model"); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-h.text:
				if got != tc.want {
					t.Fatalf("answered as %q, want %q", got, tc.want)
				}
			case <-ctx.Done():
				t.Fatal("no answer")
			}
		})
	}
}

// SetMode works for a list of modes and for an option, and an unconfirmed or
// unknown mode is an error.
func TestSetMode(t *testing.T) {
	for _, tc := range []struct{ agent, mode, fail string }{
		{"mode", "read-only", ""},
		{"mode-option", "read-only", ""},
		{"mode-lie", "read-only", "reports"},
		{"mode", "plan", "offered: full, read-only"},
		{"none", "plan", "does not offer"},
	} {
		t.Run(tc.agent+"/"+tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(self, "-test.run=^TestModelAgentHelper$")
			cmd.Env = append(os.Environ(), "ACP_MODEL_AGENT="+tc.agent)
			h := &textHandler{text: make(chan string, 4)}
			c, err := NewClient(ctx, h, cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			id, err := c.NewSession(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			err = c.SetMode(ctx, tc.mode)
			if tc.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fail) {
					t.Fatalf("err = %v, want %q", err, tc.fail)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Prompt(ctx, id, "which mode"); err != nil {
				t.Fatal(err)
			}
			if got := <-h.text; !strings.HasSuffix(got, tc.mode) {
				t.Fatalf("the agent runs in %q, want %s", got, tc.mode)
			}
		})
	}
}
