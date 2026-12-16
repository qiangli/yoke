package fleet

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/spf13/cobra"
)

func newAgentRename(opts []Option) *cobra.Command {
	return &cobra.Command{
		Use:   "rename MEMBER NEW-NAME",
		Short: "Change a member's canonical name while retaining its id and mail",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return New(opts...).RenameAgent(cmd.Context(), args[0], args[1])
		},
	}
}

// Only canonical names and their immutable history are durable keys. A
// nickname, binding, role, instance or remote address confers no mailbox.
func MemberKey(name string) string {
	if name == "" || strings.ContainsAny(name, "@:+/") {
		return name
	}
	a, ok := New().Agent(name)
	if !ok {
		return name
	}
	for _, n := range append([]string{a.Name, a.ID}, a.Previous...) {
		if strings.EqualFold(n, name) {
			return a.ID
		}
	}
	return name
}

func SameMember(a, b string) bool {
	return strings.EqualFold(a, b) || a != "" && b != "" && strings.EqualFold(MemberKey(a), MemberKey(b))
}

// Edit a copy so readers never see a temporary identity from an editor save.
// Compare the sparse envelope itself: a single file can overlay many members.
func editMemberFile(path string, edit func(string) error) error {
	original, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "agent-edit-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	draft := filepath.Join(dir, filepath.Base(path))
	if err := os.WriteFile(draft, original, 0600); err != nil {
		return err
	}
	if err := edit(draft); err != nil {
		return err
	}
	data, err := os.ReadFile(draft)
	if err != nil || bytes.Equal(original, data) {
		return err
	}
	var before, after AgentFile
	if err := yaml.Unmarshal(original, &before); err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, &after); err != nil {
		return err
	}
	if len(before.Agents) != len(after.Agents) {
		return fmt.Errorf("fleet: use agent add or retire to change membership")
	}
	for i, a := range before.Agents {
		b := after.Agents[i]
		if a.ID != b.ID || a.Name != b.Name || !slices.Equal(a.Previous, b.Previous) {
			return fmt.Errorf("fleet: member identity is fixed; use agent rename MEMBER NEW-NAME")
		}
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(original, current) {
		return fmt.Errorf("fleet: member changed during edit; reopen and retry")
	}
	return writeEntry(filepath.Dir(path), strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), data)
}
