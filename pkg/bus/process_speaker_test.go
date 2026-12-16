package bus

import (
	"errors"
	"os/user"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"os"
)

func TestProcessSpeaker(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	for _, k := range []string{"BASHY_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE_UUID", "WEAVE_AGENT"} {
		t.Setenv(k, "")
	}
	walk := func(f func(int) bool) int {
		for _, pid := range []int{60, 50, 40, 30, 20} {
			if f(pid) {
				return pid
			}
		}
		return 0
	}
	harness := func(pid int) (string, bool) {
		if pid == 50 {
			return "codex", false
		}
		return "", false
	}
	attended := func(int) bool { return true }
	cards := []room.Card{{PID: 40, HarnessPID: 51, Member: "other"}, {PID: 40, HarnessPID: 50, Member: "bob"}}
	s, ok, err := processSpeaker(cards, walk, harness, attended)
	if err != nil || !ok || s.Name != "bob" || s.Channel != "" {
		t.Fatal(s, err)
	}
	if _, err := s.author("other"); err == nil {
		t.Fatal("member could impersonate a sibling")
	}
	t.Setenv("BASHY_AGENT", "bob")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/bob")
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	s, ok, err = processSpeaker(nil, walk, harness, attended)
	if err != nil || !ok || s.Name != owner.Username || s.Channel != "codex" {
		t.Fatal(s, err)
	}
	if _, err := s.author("bob"); err == nil {
		t.Fatal("forged member")
	}
	if _, ok, err := processSpeaker(nil, walk, harness, func(int) bool { return false }); ok || !errors.Is(err, ErrAgentIDRequired) || !strings.Contains(err.Error(), "terminal") {
		t.Fatal(err)
	}
	if _, ok, err := processSpeaker([]room.Card{{PID: 41, HarnessPID: 50, Member: "bob"}}, walk, harness, attended); ok || !errors.Is(err, ErrAgentIDRequired) {
		t.Fatal("missing launcher", err)
	}
}

func TestStampAdHocIdentityUsesLiveDispatcherRecord(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	for _, k := range []string{"BASHY_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE_UUID", "WEAVE_AGENT"} {
		t.Setenv(k, "")
	}
	t.Cleanup(func() { frontDoorSpeaker.Store(nil); principal.RecordHarness("") })
	card := room.Card{ID: "worker", PID: os.Getppid(), Nick: "robin"}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(card.ID)
	if err := card.RecordDispatch(os.Getpid(), "robin"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := StampAdHocIdentity(); err != nil || !ok {
		t.Fatal(err)
	}
	if name, err := ResolveAuthoredActor(""); err != nil || name != "robin" {
		t.Fatal(name, err)
	}
	if !principal.ResolveCaller().IsAgent() {
		t.Fatal("dropping launcher hints gave person-only authority")
	}
	t.Setenv("BASHY_AGENT", "mallory")
	if _, err := BoardIdentity("mallory"); err == nil {
		t.Fatal("environment changed the live speaker")
	}
}

func fixtureSpeaker(chain ...[]string) (ProcessSpeaker, bool, error) {
	names := harnessNames([]fleet.Tool{
		{Name: "zero-ycode", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: "bashy"}},
		{Name: "vendor", Kind: fleet.ToolKindCLI},
	})
	walk := func(f func(int) bool) int {
		for i := range chain {
			if f(i + 10) {
				return i + 10
			}
		}
		return 0
	}
	return processSpeaker(nil, walk, func(pid int) (string, bool) {
		p := chain[pid-10]
		return classifyAncestor(names, "/bin/bashy", p[0], p[1], p[2:])
	}, func(pid int) bool { return chain[pid-10][0] == "attended" })
}

func TestSupervisedServiceSpeaker(t *testing.T) {
	for _, args := range [][]string{{"supervisord"}, {"service", "run", "meet"}} {
		monitor := append([]string{"bashy", "/bin/bashy", "bashy"}, args...)
		s, ok, err := fixtureSpeaker([]string{"bashy", "/bin/bashy", "bashy", "weave", "conduct"}, monitor)
		if err != nil || !ok || s.Channel != "service" || s.Name == "" {
			t.Fatal(s, err)
		}
	}
}

func TestAttendedHarnessBackgroundSpeaker(t *testing.T) {
	vendor := []string{"attended", "/versions/12", "vendor"}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, chain := range [][][]string{{vendor}, {{"bashy", "/bin/bashy", "bashy", "exec"}, {"sh", "/bin/sh", "sh"}, vendor}} {
		s, ok, err := fixtureSpeaker(chain...)
		if err != nil || !ok || s.Name != owner.Username || s.Channel != "vendor" {
			t.Fatal(s, err)
		}
	}
}

func TestDetachedHarnessCannotClaimService(t *testing.T) {
	t.Setenv("BASHY_AGENT", "owner")
	_, ok, err := fixtureSpeaker([]string{"sh", "/bin/sh", "bashy", "supervisord"}, []string{"vendor", "/bin/vendor", "vendor"}, []string{"bashy", "/bin/bashy", "bashy", "supervisord"})
	if ok || !errors.Is(err, ErrAgentIDRequired) || !strings.Contains(AgentIDGuidance(), "bashy service restart") {
		t.Fatal(err)
	}
}
