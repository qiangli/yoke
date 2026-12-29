package fleet

import "strings"

// ACPOnly reports a tool whose one launch is its ACP command.
func (l ToolLaunch) ACPOnly() bool {
	return strings.TrimSpace(l.ACPExec) != "" && strings.TrimSpace(l.Exec) == "" && strings.TrimSpace(l.SteerExec) == ""
}
