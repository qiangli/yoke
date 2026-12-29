package fleet

import "strings"

// ACPOnly reports a tool whose one launch is its ACP command.
func (l ToolLaunch) ACPOnly() bool {
	return strings.TrimSpace(l.ACPExec) != "" && strings.TrimSpace(l.Exec) == "" && strings.TrimSpace(l.SteerExec) == ""
}

// ACPDeliversModel reports that an ACP launch can carry the bound model: on
// the acp_exec command line, as a choice in the session, or through the launch
// env or setup.
func (t Tool) ACPDeliversModel() bool {
	l := t.CLI.Launch
	return l.ACPSessionModel || strings.Contains(l.ACPExec, ModelToken) || t.ModelViaLaunch()
}

// ACPArgs renders the arguments of acp_exec. With no model its flag is dropped.
func (t Tool) ACPArgs(modelID string) []string {
	argv := t.renderLaunch(t.CLI.Launch.ACPExec, "", modelID, "", "")
	if len(argv) == 0 {
		return nil
	}
	return argv[1:]
}
