package bus

import (
	"fmt"
	"os"
	"os/user"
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

func processSpeaker(cards []room.Card, walk func(func(int) bool) int, harness func(int) string, attended func(int) bool) (ProcessSpeaker, bool, error) {
	var member, tool string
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
			if name := harness(pid); name != "" {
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
	names := map[string]string{}
	tools, _ := fleet.New().Tools(true)
	for _, tool := range tools {
		if tool.Kind != "cli" {
			continue
		}
		for _, n := range []string{tool.Name, tool.Binary()} {
			if key := processBaseName(n); key != "" {
				names[key] = tool.Name
			}
		}
	}
	return processSpeaker(cards, NearestAncestor, func(pid int) string {
		if pid == os.Getpid() {
			return ""
		}
		n, _ := processName(pid)
		if tool := names[processBaseName(n)]; tool != "" {
			return tool
		}
		n, _ = processInvokedName(pid)
		return names[processBaseName(n)]
	}, harnessAttended)
}
