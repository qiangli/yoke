package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
)

// Role is a seat and its reporting line. A nil Budget is distinct from zero points.
type Role struct {
	Label     string     `json:"label"`
	ReportsTo string     `json:"reports_to,omitempty"`
	Scope     string     `json:"scope"`
	Holder    string     `json:"holder,omitempty"`
	Decides   *Decisions `json:"decides,omitempty"`
	Budget    *int32     `json:"budget,omitempty"`
	Expires   time.Time  `json:"expires,omitzero"`
}

// Decisions describes the kinds, sprint limits, and risk tags a role may answer.
type Decisions struct {
	Kinds     []string  `json:"kinds"`
	Sprints   []string  `json:"sprints,omitempty"`
	AllowRisk []string  `json:"allow_risk,omitempty"`
	Expires   time.Time `json:"expires,omitzero"`
	// Delegate is the agent a person's delegation names (steward link only):
	// the scope applies only while that agent holds the link (Sprint 791).
	Delegate string `json:"delegate,omitempty"`
}

// StewardDecisions is provided by the approvals package, which owns the
// person's standing delegation.
var StewardDecisions func(time.Time) *Decisions

// StewardMember returns the canonical member name of the running steward when
// its supervisor session record is live and its epoch equals the seat's epoch.
// For display and reporting only; authority (heldBy, fencing) stays on the seat.
var StewardMember = defaultStewardMember

type teamChange struct {
	Verb    string `json:"verb"`
	Role    string `json:"role"`
	Author  string `json:"author"`
	Channel string `json:"channel,omitempty"`
}

type roster struct {
	LastChange *teamChange       `json:"last_change,omitempty"`
	Holds      []assistantHold   `json:"assistant_holds,omitempty"`
	History    []string          `json:"assistant_history,omitempty"`
	Roles      map[string]Role   `json:"roles"`
	Assistant  string            `json:"assistant,omitempty"`
	Owner      string            `json:"owner,omitempty"`
	SetupUndo  []SetupUndoRecord `json:"setup_undo,omitempty"`
}

func storePath() (string, error) {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(home, ".bashy")
	}
	return filepath.Join(home, "team", "roles.json"), nil
}

func load(path string) (roster, error) {
	var r roster
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		r.Roles = make(map[string]Role)
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("decode %s: %w", path, err)
	}
	if r.Roles == nil {
		r.Roles = make(map[string]Role)
	}
	for key, entry := range r.Roles {
		if !validLabel(key) || reserved(key) || key != entry.Label || normalizeLabel(key) != key {
			return r, fmt.Errorf("invalid custom role record %q in %s", key, path)
		}
	}
	return r, nil
}

func save(path string, r roster) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "roles-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(append(data, '\n'))
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// update holds a file lock across read, authorization, validation, and replace.
func update(path string, mutate func(*roster, graph) (mutation, error)) (Role, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Role{}, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "update team roles"})
	if err != nil {
		return Role{}, err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return Role{}, err
	}
	now := time.Now()
	r.refresh(now)
	fixed, err := spine(now, r)
	if err != nil {
		return Role{}, err
	}
	change, err := mutate(&r, fixed.withCustom(r, now))
	if err != nil {
		return Role{}, err
	}
	if err := fixed.withCustom(r, now).validate(r, change); err != nil {
		return Role{}, err
	}
	if change.actor.name != "" {
		r.LastChange = &teamChange{Verb: change.verb, Role: change.role.Label, Author: change.actor.name, Channel: change.actor.channel}
	}
	if err := save(path, r); err != nil {
		return Role{}, err
	}
	return change.role, nil
}

func init() {
	bus.RegisterHostRoles(hostRoles)
}

// Keep topics distinct when the bus turns a topic into a portable file name.
// Escape both the colon separator and the escape character in custom labels.
var topicRef = strings.NewReplacer("_", "_5f", ":", "_3a")

// hostRoles resolves the holder at read time so a vacancy or handoff preserves
// mail already addressed to the seat.
func hostRoles() []bus.HostRole {
	path, err := storePath()
	if err != nil {
		return nil
	}
	now := time.Now()
	r, err := currentRoster(path, now)
	if err != nil {
		return nil
	}
	out := make([]bus.HostRole, 0, len(r.Roles)+1)
	r.Roles["assistant"] = r.assistantLink(now).Role
	for _, entry := range r.Roles {
		holder := entry.Holder
		if !entry.Expires.IsZero() && !entry.Expires.After(now) {
			holder = ""
		}
		id, _ := bus.ExplicitInstanceID(holder)
		address := role.Assignment{Kind: role.Team, Ref: topicRef.Replace(entry.Label)}
		out = append(out, bus.HostRole{
			Label: entry.Label, Topic: address.Topic(), Holder: holder, HolderInstance: id,
		})
	}
	return out
}

// RoleScope returns the scope of the role labelled label in this host's
// roster ("app:professional", "sprint:824", ...). ok is false when there is
// no such role or the roster cannot be read.
func RoleScope(label string) (scope string, ok bool) {
	path, err := storePath()
	if err != nil {
		return "", false
	}
	r, err := load(path)
	if err != nil {
		return "", false
	}
	role, found := r.Roles[normalizeLabel(label)]
	if !found {
		return "", false
	}
	return role.Scope, true
}
