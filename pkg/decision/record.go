// Package decision records local decisions for replay and human-labelled examples.
package decision

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/policy/audit"
)

const (
	Schema   = "bashy-decision-v1"
	Approval = "approval"
	Guard    = "guard"
	Route    = "route"
	Answer   = "answer"
	Level    = "level"
	Stop     = "stop"
)

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label,omitempty"`
	Kind  string `json:"kind,omitempty"`
}

type Decider struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Version    string `json:"version,omitempty"`
	OnBehalfOf string `json:"on_behalf_of,omitempty"`
}

type Subject struct {
	Argv    []string `json:"argv,omitempty"`
	Effects []string `json:"effects,omitempty"`
	Token   string   `json:"token,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
}

type Scope struct {
	Run     string   `json:"run,omitempty"`
	Session string   `json:"session,omitempty"`
	Sprint  string   `json:"sprint,omitempty"`
	Story   string   `json:"story,omitempty"`
	Level   string   `json:"level,omitempty"`
	Cap     []string `json:"cap,omitempty"`
}

type Links struct {
	ApprovalID string `json:"approval_id,omitempty"`
	AuditHash  string `json:"audit_hash,omitempty"`
	TraceID    string `json:"trace_id,omitempty"`
	SpanID     string `json:"span_id,omitempty"`
}

type Outcome struct {
	Status string `json:"status"`
	Exit   *int   `json:"exit,omitempty"`
}

type Record struct {
	Schema     string         `json:"schema"`
	ID         string         `json:"id"`
	At         time.Time      `json:"at"`
	Kind       string         `json:"kind"`
	Question   string         `json:"question"`
	Key        string         `json:"key"`
	Options    []Option       `json:"options"`
	Choice     string         `json:"choice"`
	Reason     string         `json:"reason"`
	Decider    Decider        `json:"decider"`
	Via        string         `json:"via"`
	Authority  string         `json:"authority"`
	Confidence *float64       `json:"confidence,omitempty"`
	Subject    Subject        `json:"subject"`
	Scope      Scope          `json:"scope"`
	Actor      audit.Actor    `json:"actor"`
	Links      Links          `json:"links"`
	Replay     map[string]any `json:"replay"`
	Labelled   bool           `json:"labelled"`
	Outcome    *Outcome       `json:"outcome,omitempty"`
	Reverses   bool           `json:"reverses,omitempty"`
	Ref        string         `json:"ref,omitempty"`
}

func NewID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func Path() (string, error) {
	home := os.Getenv("BASHY_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".bashy")
	}
	return filepath.Join(home, "decisions", "decisions.jsonl"), nil
}

// KeyOf returns the rule key for a whitespace-normalized question and its ordered options.
func KeyOf(question string, options []Option) string {
	key, _ := json.Marshal([]any{strings.Join(strings.Fields(question), " "), options})
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// Append writes one complete JSON line in a single append. No exporter or bus
// observes this file. A successful return includes the durability barrier.
func Append(r Record) error {
	path, err := Path()
	if err != nil {
		return err
	}
	if err := CheckTestWritePath(path); err != nil {
		return err
	}
	if r.ID == "" {
		r.ID = NewID()
	}
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	r.Key = KeyOf(r.Question, r.Options)
	if r.Links.TraceID == "" {
		r.Links.TraceID = r.ID
	}
	r.Schema = Schema
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}
