package inboxcmd

import (
	"errors"
	"fmt"
	"io"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/commandcobra"
	"github.com/qiangli/yoke/pkg/commswire"
)

// Run mirrors the agentos `case "inbox"` contract: silent exits stay
// silent, everything else is reported as "bashy inbox: ERR", and the exit
// status comes from inboxCommandExitCode.
func Run(args []string, stdout, stderr io.Writer) int {
	wireMessageBoard()
	cmd := newUnifiedInboxCmd()
	cmd.PersistentPreRunE = commswire.CheckSpeaker
	cmd.SetOut(stdout)
	cmd.SetErr(stderr)
	return commandcobra.RunCobraArgs(cmd, args, "", func(err error) int {
		if !inboxSilentExit(err) {
			fmt.Fprintf(stderr, "bashy inbox: %v\n", err)
		}
		if errors.Is(err, bus.ErrAgentIDRequired) {
			return 2
		}
		return inboxCommandExitCode(err)
	})
}
