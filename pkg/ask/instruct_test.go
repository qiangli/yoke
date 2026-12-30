package ask

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ctty"
)

const howTo = "Create it yourself, I am signed in in Chrome"

func offered(r *Request) { r.Instruction = true }

// The dialog's second field reaches the requester as an error, never a value.
func TestDialogInstructionIsNotAValue(t *testing.T) {
	isolate(t)
	r := newTestRequest(t, offered)
	fakeDialog(t, func(_ ctty.Channel, req ctty.Request) ([]byte, error) {
		req.OnInstruction(howTo)
		return nil, ctty.ErrInstructed
	})
	status, v, err := runObtain(t, r, ctty.Probe{Requested: ctty.ChannelAuto, GUI: true})
	var ie *InstructionError
	if !errors.As(err, &ie) || ie.Text != howTo || v != nil {
		t.Fatalf("value %q, err %v", v, err)
	}
	if strings.Contains(status, "bashy ask claim") {
		t.Error("asked a second time after the person had answered")
	}
}

func TestValueWithInstructionKeepsBoth(t *testing.T) {
	isolate(t)
	r := newTestRequest(t, offered)
	fakeDialog(t, func(_ ctty.Channel, req ctty.Request) ([]byte, error) {
		req.OnInstruction("only for this release")
		return []byte("the-value"), nil
	})
	status, v, err := runObtain(t, r, ctty.Probe{Requested: ctty.ChannelAuto, GUI: true})
	if err != nil || string(v) != "the-value" || !strings.Contains(status, "only for this release") {
		t.Fatalf("value %q, err %v, status %q", v, err, status)
	}
}

func TestRendezvousInstruction(t *testing.T) {
	for _, noSocket := range []string{"", "1"} {
		t.Run("nosocket="+noSocket, func(t *testing.T) {
			isolate(t)
			t.Setenv(NoSocketEnv, noSocket)
			r := newTestRequest(t, offered)
			errc := make(chan error, 1)
			go func() {
				_, err := waitForAnswer(r, &bytes.Buffer{})
				errc <- err
			}()
			waitFor(t, func() bool { return channelReady(r.ID) })
			cmd := newAnswerCmd()
			cmd.SetArgs([]string{"--instruction", r.ID})
			cmd.SetIn(strings.NewReader(howTo + "\n"))
			cmd.SetErr(&bytes.Buffer{})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			var ie *InstructionError
			if err := <-errc; !errors.As(err, &ie) || ie.Text != howTo {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestInstructionRefusedWhenNotOffered(t *testing.T) {
	isolate(t)
	if err := Instruct(newTestRequest(t), howTo); err == nil {
		t.Fatal("a value-only request accepted an instruction")
	}
}

// A key in the visible field must reach neither the transcript nor the error.
func TestInstructionWithAKeyIsWithheld(t *testing.T) {
	for _, key := range []string{
		"dop_v1_" + strings.Repeat("0a1b", 16),
		"ghp_" + strings.Repeat("a1B2", 9),
		"sk-ant-api03-" + strings.Repeat("Zz9", 12),
	} {
		err := instructed("use " + key + " please")
		if !errors.Is(err, errInstructionHasKey) || strings.Contains(err.Error(), key) {
			t.Errorf("key was not withheld: %v", err)
		}
	}
	for _, text := range []string{
		howTo,
		"See https://cloud.digitalocean.com/account/api/tokens and take registry read",
		"It is in the vault as do/orbit/agent-2026, item 6f1c2a34-9b1e-4c55-8a11-0d3f5e7a9b10",
	} {
		var ie *InstructionError
		if err := instructed(text); !errors.As(err, &ie) || ie.Text != text {
			t.Errorf("%q was refused: %v", text, err)
		}
	}
}

// The whole command: nothing on stdout, no value file, the offer only for secrets.
func TestAskCommandInstruction(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		offered bool
	}{
		{nil, true},
		{[]string{"--stdout"}, true},
		{[]string{"--kind", "secret"}, true},
		{[]string{"--instruction=false"}, false},
		{[]string{"--kind", "text"}, false},
		{[]string{"--secret=false"}, false},
		{[]string{"--kind", "text", "--instruction"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			dir := isolate(t)
			fakeDialog(t, func(_ ctty.Channel, req ctty.Request) ([]byte, error) {
				if got := req.OnInstruction != nil; got != tc.offered {
					t.Errorf("offered = %v, want %v", got, tc.offered)
				}
				if req.OnInstruction == nil {
					return nil, ctty.ErrDeclined
				}
				req.OnInstruction(howTo)
				return nil, ctty.ErrInstructed
			})
			var out bytes.Buffer
			cmd := newAskCmd()
			cmd.SetArgs(append([]string{"--channel", "gui"}, tc.args...))
			cmd.SetOut(&out)
			cmd.SetErr(&bytes.Buffer{})
			err := cmd.Execute()
			var ie *InstructionError
			if errors.As(err, &ie) != tc.offered || out.Len() != 0 {
				t.Fatalf("err %v, stdout %q", err, out.String())
			}
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err == nil && d.Name() == valueFile {
					t.Errorf("a value file was written: %s", p)
				}
				return nil
			})
		})
	}
}
