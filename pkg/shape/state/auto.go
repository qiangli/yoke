// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// Host controls for unattended shaping (incident repair and every other
// source that shapes without a person asking): an opt-in switch, a one-run
// override and one append-only decision log, all under <home>/shape.
const (
	autoOffFile      = "auto.off"
	autoOnFile       = "auto.on"
	autoOverrideFile = "auto.override"
	autoLogFile      = "auto-decisions.jsonl"
)

// AutoDecision is one line of the decision log.
type AutoDecision struct {
	RevertNS  int64     `json:"revert_ns,omitempty"`
	Candidate string    `json:"candidate,omitempty"` // the attempt's candidate id, when it has one
	Rev       string    `json:"rev,omitempty"`
	Base      string    `json:"base,omitempty"`
	Agent     string    `json:"agent,omitempty"`
	Principal string    `json:"principal,omitempty"`
	Actor     string    `json:"actor,omitempty"` // caller who made the decision
	Line      string    `json:"line,omitempty"`
	Problem   string    `json:"problem,omitempty"`
	Why       string    `json:"why,omitempty"`
	Expect    string    `json:"expect,omitempty"`
	By        string    `json:"by,omitempty"`
	Client    string    `json:"client,omitempty"` // calling client of a gateway call (a vendor chat UI's OAuth client name); attribution, never an identity
	Time      time.Time `json:"time"`
	Event     string    `json:"event"` // trigger, attempt, verdict, activation, refusal, reject, undo, restore, override, switch
	App       string    `json:"app,omitempty"`
	Source    string    `json:"source,omitempty"` // e.g. incident
	Ref       string    `json:"ref,omitempty"`    // the source's item, e.g. an incident id
	Result    string    `json:"result"`
	Detail    string    `json:"detail,omitempty"`
	// Spec is the digest of the spec the event's revision was verified
	// against (a verdict, an activation, an undo or a restore).
	Spec string `json:"spec,omitempty"`
}

func autoPath(home, name string) (string, error) {
	if strings.TrimSpace(home) == "" {
		return "", errors.New("shape: empty Bashy home")
	}
	return filepath.Join(home, "shape", name), nil
}

// AutoLogPath is the decision log file under home.
func AutoLogPath(home string) (string, error) { return autoPath(home, autoLogFile) }

// AutoEnabled reports whether unattended shaping is explicitly enabled.
// A legacy off marker takes precedence over the opt-in.
func AutoEnabled(home string) bool {
	on, err := autoPath(home, autoOnFile)
	if err != nil {
		return false
	}
	if _, err := os.Stat(on); err != nil {
		return false
	}
	off := filepath.Join(filepath.Dir(on), autoOffFile)
	_, err = os.Lstat(off)
	return errors.Is(err, os.ErrNotExist)
}

// SetAuto turns unattended shaping on or off and logs the change. Turning
// it off also drops an unused override.
func SetAuto(home string, on bool) (err error) {
	result := "off"
	if on {
		result = "on"
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("shape: cannot set automation %s: %w; check the Bashy home is writable and retry bashy shape auto %s", result, err, result)
		}
	}()

	p, err := autoPath(home, autoOnFile)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(dir, "auto.lock"), 5*time.Second,
		lockfile.Holder{Intent: "set shape automation"})
	if err != nil {
		return err
	}
	defer lock.Release()

	if on {
		if err := os.WriteFile(p, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, autoOffFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = os.Remove(filepath.Join(dir, autoOverrideFile))
	}
	return LogAuto(home, AutoDecision{Event: "switch", Result: result})
}

// ArmAutoOverride lets the next unattended run exceed the host bound. A
// reason is required and is logged.
func ArmAutoOverride(home, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return errors.New("shape: --override requires --reason")
	}
	p, err := autoPath(home, autoOverrideFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p, []byte(reason+"\n"), 0o600); err != nil {
		return err
	}
	return LogAuto(home, AutoDecision{Event: "override", Result: "armed", Detail: reason})
}

// AutoOverridePending returns the reason of an armed, unused override.
func AutoOverridePending(home string) (string, bool) {
	p, err := autoPath(home, autoOverrideFile)
	if err != nil {
		return "", false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// TakeAutoOverride consumes an armed override: exactly one caller gets it.
func TakeAutoOverride(home string) (string, bool) {
	reason, ok := AutoOverridePending(home)
	if !ok {
		return "", false
	}
	p, _ := autoPath(home, autoOverrideFile)
	if err := os.Remove(p); err != nil {
		return "", false // another run took it
	}
	return reason, true
}

// LogAuto appends one decision to the log. Each call is one write of one
// line on an append-only descriptor, so concurrent writers do not interleave.
func LogAuto(home string, d AutoDecision) error {
	if d.Client == "" {
		d.Client = CleanClient(os.Getenv(ClientEnv))
	}
	p, err := AutoLogPath(home)
	if err != nil {
		return err
	}
	if d.Time.IsZero() {
		d.Time = time.Now().UTC()
	}
	return appendJSONLine(p, d)
}

func appendJSONLine(path string, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// ReadAutoLog returns the logged decisions, oldest first. A missing log is
// empty; a line that does not parse is skipped.
func ReadAutoLog(home string) ([]AutoDecision, error) {
	p, err := AutoLogPath(home)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []AutoDecision
	for _, line := range strings.Split(string(b), "\n") {
		var d AutoDecision
		if strings.TrimSpace(line) == "" || json.Unmarshal([]byte(line), &d) != nil {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

// ClientEnv carries the calling client's name to a shape command the pull
// conductor runs for a gateway call, so every decision line that process
// writes is attributed to it.
const ClientEnv = "BASHY_SHAPE_CLIENT"

// CleanClient bounds a client name to one printable line of at most 64
// runes. The name comes from the caller's client registration, so it is
// kept as text and never trusted as an identity.
func CleanClient(name string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(name) {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		if n == 64 {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
