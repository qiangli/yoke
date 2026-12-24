package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// The board reads its verbs in process. A verb may say something on stderr and
// still answer: sprint board reports each card it creates on this host from a
// committed record. That line used to land ahead of the JSON, and the sprint
// source failed with "invalid character 's'" on any host that has such
// records, so the board showed no sprints for that refresh
// (TestSprintReadyPanel and TestWorkPanelHandoffAndSubmission, red only there).
func TestExecuteJSONKeepsStderrOutOfTheResult(t *testing.T) {
	const said = "sprint: created #958 [backlog] on this host from its record"
	cmd := &cobra.Command{Use: "probe", RunE: func(cmd *cobra.Command, _ []string) error {
		fmt.Fprintln(cmd.ErrOrStderr(), said)
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"status": "ok"})
	}}
	raw, reported, err := executeJSON(cmd)
	var env wireEnvelope
	if err != nil || json.Unmarshal(raw, &env) != nil || env.Status != "ok" {
		t.Fatalf("a stderr line came ahead of the JSON: %v %s", err, raw)
	}
	// What the verb said is not dropped: it is the source's warning.
	b := &Board{}
	note(b, "sprint", reported)
	if len(b.Warnings) != 1 || !strings.HasPrefix(b.Warnings[0], "sprint: "+said) {
		t.Fatalf("what the verb reported was dropped: %v", b.Warnings)
	}
	// A failure still carries what the command said.
	failing := &cobra.Command{Use: "fail", RunE: func(cmd *cobra.Command, _ []string) error {
		fmt.Fprintln(cmd.ErrOrStderr(), "sprint: the store is locked")
		return errors.New("exit 1")
	}}
	if _, _, err = executeJSON(failing); err == nil || !strings.Contains(err.Error(), "the store is locked") {
		t.Fatalf("a failure lost its stderr: %v", err)
	}
}
