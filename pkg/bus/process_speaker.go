package bus

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// ProcessSpeaker is attribution for authored messages only. It is not a
// principal, signature, or confirmation of a person-only action.
type ProcessSpeaker struct{ Name, Channel string }

var frontDoorSpeaker atomic.Pointer[ProcessSpeaker]

func CurrentSpeaker() (ProcessSpeaker, bool) {
	if s := frontDoorSpeaker.Load(); s != nil {
		return *s, true
	}
	return ProcessSpeaker{}, false
}

func (s ProcessSpeaker) author(requested string) (string, error) {
	if requested != "" && !strings.EqualFold(s.Name, requested) && (s.Channel != "" || !fleet.SameMember(resolveBoardName(requested), s.Name)) {
		return "", authoredActorRefusal(requested, s.Name, "the launch belongs to a different speaker")
	}
	return s.Name, nil
}

func processSpeaker(cards []room.Card, walk func(func(int) bool) int, classify func(int) (string, bool), attended func(int) bool) (ProcessSpeaker, bool, error) {
	var member, tool string
	var supervised bool
	var parent, nearest int
	walk(func(pid int) bool {
		for _, c := range cards {
			if c.HarnessPID != pid || c.Member == "" {
				continue
			}
			if c.HarnessStart != "" {
				if start, ok := room.PIDStart(pid); !ok || start != c.HarnessStart {
					continue
				}
			}
			member = c.Member
			parent = c.PID
			return true
		}
		if nearest == 0 {
			name, service := classify(pid)
			if service {
				supervised = true
				return true
			}
			if name != "" {
				nearest, tool = pid, name
			}
		}
		return false
	})
	if member != "" {
		if parent <= 1 || walk(func(pid int) bool { return pid == parent }) == 0 {
			return ProcessSpeaker{}, false, ErrAgentIDRequired
		}
		return ProcessSpeaker{Name: member}, true, nil
	}
	if supervised {
		_, host := fleet.PairedHostIdentity()
		if host == "" {
			host, _ = os.Hostname()
		}
		if host == "" {
			host = "outpost"
		}
		return ProcessSpeaker{Name: host, Channel: "service"}, true, nil
	}
	if nearest == 0 {
		return ProcessSpeaker{}, false, nil
	}
	if attended(nearest) {
		if owner, err := user.Current(); err == nil && owner.Username != "" {
			return ProcessSpeaker{Name: owner.Username, Channel: tool}, true, nil
		}
	}
	return ProcessSpeaker{}, false, fmt.Errorf("%w: detached %s session, reopen it in your terminal or launch a roster member through the dispatcher", ErrAgentIDRequired, tool)
}

func identifyProcess() (ProcessSpeaker, bool, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return ProcessSpeaker{}, false, fmt.Errorf("%w: cannot read launch records: %v", ErrAgentIDRequired, err)
	}
	tools, _ := fleet.New().Tools(true)
	names := harnessNames(tools)
	self, _ := os.Executable()
	return processSpeaker(cards, NearestAncestor, func(pid int) (string, bool) {
		if pid == os.Getpid() {
			return "", false
		}
		n, _ := processName(pid)
		exe, args := processCommand(pid)
		return classifyAncestor(names, self, n, exe, args)
	}, harnessAttended)
}

// A tool can use bashy as its launcher. That does not turn bashy itself
// into a vendor harness. Prefer canonical tool names over shared aliases.
func harnessNames(tools []fleet.Tool) map[string]string {
	names := map[string]string{}
	for _, t := range tools {
		if t.Kind != fleet.ToolKindCLI {
			continue
		}
		if key := processBaseName(t.Binary()); key != "" && key != "bashy" {
			names[key] = t.Name
		}
	}
	for _, t := range tools {
		if t.Kind == fleet.ToolKindCLI {
			names[processBaseName(t.Name)] = t.Name
		}
	}
	delete(names, "bashy")
	return names
}

// Only an actual host executable running a monitor verb is a service
// boundary. Neither argv[0] nor an inherited vendor marker establishes it.
func classifyAncestor(names map[string]string, self, comm, exe string, args []string) (string, bool) {
	if exe != "" && (exe == self || (filepath.Base(exe) == "bashy" && filepath.Dir(exe) == filepath.Dir(self))) {
		if len(args) > 1 {
			switch args[1] {
			case "supervisord":
				return "", true
			case "service":
				return "", len(args) > 2 && args[2] == "run"
			case "genie", "ycode":
				return "ycode", false
			}
		}
		return "", false
	}
	if len(args) > 0 {
		if tool := names[processBaseName(args[0])]; tool != "" {
			return tool, false
		}
	}
	return names[processBaseName(comm)], false
}
