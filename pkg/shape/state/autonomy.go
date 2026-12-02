// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The autonomy level of a shaped app: observe, approve or auto. Unset means
// today's behaviour. One small file per host under <home>/shape; every
// change is also a line of the decision log.
const (
	autonomyFile   = "autonomy.json"
	autoActiveFile = "auto-active.json"
)

// AutonomyLevel is one record of the level file.
type AutonomyLevel struct {
	App   string    `json:"app"`
	User  string    `json:"user,omitempty"` // empty: the whole app
	Level string    `json:"level"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

func autonomyKey(app, user string) string {
	return strings.ToLower(strings.TrimSpace(app)) + "\x00" + strings.ToLower(strings.TrimSpace(user))
}

func readAutonomy(home string) (map[string]AutonomyLevel, error) {
	p, err := autoPath(home, autonomyFile)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]AutonomyLevel{}, nil
	}
	if err != nil {
		return nil, err
	}
	var list []AutonomyLevel
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	m := make(map[string]AutonomyLevel, len(list))
	for _, l := range list {
		m[autonomyKey(l.App, l.User)] = l
	}
	return m, nil
}

// ReadAutonomy returns the level set for user of app, falling back to the
// level of the whole app. ok is false when neither is set. A damaged file
// reads as unset-with-error so callers can fail closed.
func ReadAutonomy(home, app, user string) (AutonomyLevel, bool, error) {
	m, err := readAutonomy(home)
	if err != nil {
		return AutonomyLevel{}, false, err
	}
	if user != "" {
		if l, ok := m[autonomyKey(app, user)]; ok {
			return l, true, nil
		}
	}
	l, ok := m[autonomyKey(app, "")]
	return l, ok, nil
}

// WriteAutonomy sets (or, with an empty level, clears) one level.
func WriteAutonomy(home string, l AutonomyLevel) error {
	m, err := readAutonomy(home)
	if err != nil {
		return err
	}
	if l.At.IsZero() {
		l.At = time.Now().UTC()
	}
	if l.Level == "" {
		delete(m, autonomyKey(l.App, l.User))
	} else {
		m[autonomyKey(l.App, l.User)] = l
	}
	list := make([]AutonomyLevel, 0, len(m))
	for _, v := range m {
		list = append(list, v)
	}
	return writeJSONFile(home, autonomyFile, list)
}

// AutoActivation records the latest activation made without a person, so a
// later incident can undo exactly it.
type AutoActivation struct {
	App       string    `json:"app"`
	Candidate string    `json:"candidate"`
	Rev       string    `json:"rev"`
	Base      string    `json:"base"`
	Line      string    `json:"line,omitempty"`
	At        time.Time `json:"at"`
	Undone    bool      `json:"undone,omitempty"`
}

func readActivations(home string) (map[string]AutoActivation, error) {
	p, err := autoPath(home, autoActiveFile)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]AutoActivation{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]AutoActivation{}
	return m, json.Unmarshal(b, &m)
}

// ReadAutoActivation returns the latest unattended activation of app.
func ReadAutoActivation(home, app string) (AutoActivation, bool, error) {
	m, err := readActivations(home)
	if err != nil {
		return AutoActivation{}, false, err
	}
	a, ok := m[strings.ToLower(app)]
	return a, ok, nil
}

// WriteAutoActivation replaces the app's latest unattended activation.
func WriteAutoActivation(home string, a AutoActivation) error {
	m, err := readActivations(home)
	if err != nil {
		return err
	}
	if a.At.IsZero() {
		a.At = time.Now().UTC()
	}
	m[strings.ToLower(a.App)] = a
	return writeJSONFile(home, autoActiveFile, m)
}

func writeJSONFile(home, name string, v any) error {
	p, err := autoPath(home, name)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
