package book

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	busevent "github.com/qiangli/yoke/pkg/bus/event"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
)

const (
	Reach      = "reach"
	Chat       = "chat"
	HeraldSend = "herald-send"
	// GatewayAgent is the local scope for an assistant using the hosted gateway.
	GatewayAgent = "mcp"
)

type agentKey struct{}

// WithGatewayAgent attributes an approved gateway invocation to its local
// scope. The conductor's own identity and remote client labels are unrelated.
func WithGatewayAgent(ctx context.Context) context.Context {
	return context.WithValue(ctx, agentKey{}, GatewayAgent)
}

// Agent names the agent whose contact scope applies, or "" for the person at
// their own terminal. BASHY_AGENT names it first; without that variable the
// caller is still an agent when any other agent signal is present (another
// name variable, an agent principal, an instance, a detected harness), and
// then carries the name, or the instance, that signal gives.
func Agent(ctx context.Context) string {
	if agent, ok := ctx.Value(agentKey{}).(string); ok {
		return agent
	}
	if agent := strings.TrimSpace(os.Getenv("BASHY_AGENT")); agent != "" {
		return agent
	}
	caller := principal.ResolveCaller()
	if caller.Agent != "" {
		return caller.Agent
	}
	return caller.Instance
}

type Target struct {
	ID     string
	Email  string
	Circle string
}

func (b Book) Target(id string) Target {
	return Target{ID: id, Email: b.Members[id], Circle: b.Circles[id]}
}

func Email(value string) string {
	local, domain, ok := strings.Cut(value, "@")
	if ok && local != "" && domain != "" && !strings.Contains(domain, "@") &&
		!strings.ContainsAny(value, " \t\r\n") {
		return strings.ToLower(value)
	}
	return ""
}

type Rule struct {
	Agent  string `json:"agent"`
	Action string `json:"action"`
	Target string `json:"target"`
	Allow  bool   `json:"allow"`
}

type Decision struct {
	Time     time.Time `json:"ts"`
	Agent    string    `json:"agent"`
	Action   string    `json:"action"`
	Contact  string    `json:"contact"`
	Decision string    `json:"decision"`
	Route    string    `json:"route"`
}

func stateDir() (string, error) {
	if home := strings.TrimSpace(os.Getenv("BASHY_HOME")); home != "" {
		return home, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".bashy"), nil
}

func readRules(dir string) ([]Rule, error) {
	rules := []Rule{}
	data, err := os.ReadFile(filepath.Join(dir, "contact-scopes.json"))
	if errors.Is(err, os.ErrNotExist) {
		return rules, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func Rules() ([]Rule, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	return readRules(dir)
}

func SetRule(rule Rule) error {
	if rule.Action != Reach && rule.Action != Chat && rule.Action != HeraldSend {
		return errors.New("contacts: action must be reach, chat, or herald-send")
	}
	if strings.TrimSpace(rule.Agent) == "" || strings.TrimSpace(rule.Target) == "" ||
		strings.TrimSpace(rule.Agent) != rule.Agent || strings.TrimSpace(rule.Target) != rule.Target ||
		strings.ContainsAny(rule.Agent+rule.Target, "\r\n\x00") || rule.Target == "circle:" {
		return errors.New("contacts: specify an agent and a contact ID, email, circle:<name>, or *")
	}
	if fleet.IsUnnamedAgent(rule.Agent) {
		return fmt.Errorf("contacts: %q names a session started without a name and cannot hold a rule", rule.Agent)
	}
	if email := Email(rule.Target); email != "" && !strings.HasPrefix(rule.Target, "circle:") {
		rule.Target = email
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "contact-scopes.json")
	lock, err := lockfile.AcquireWithin(path+".lock", time.Second, lockfile.Holder{Name: "contacts scope"})
	if err != nil {
		return err
	}
	defer lock.Release()
	rules, err := readRules(dir)
	if err != nil {
		return err
	}
	rules = slices.DeleteFunc(rules, func(existing Rule) bool {
		return existing.Agent == rule.Agent && existing.Action == rule.Action && existing.Target == rule.Target
	})
	return writeJSON(path, append(rules, rule))
}

func (t Target) matchPriority(pattern string) int {
	switch {
	case t.ID == "" && t.Email == "":
		return 0
	case t.ID != "" && pattern == t.ID:
		return 4
	case Email(pattern) != "" && strings.EqualFold(pattern, t.Email):
		return 3
	case t.Circle != "" && pattern == "circle:"+t.Circle:
		return 2
	case pattern == "*":
		return 1
	default:
		return 0
	}
}

// allowTarget prefers named agent rules, then the most specific target.
func allowTarget(rules []Rule, agent, action string, target Target) bool {
	for _, name := range []string{agent, "*"} {
		best := 0
		allowed := false
		for _, rule := range rules {
			if rule.Agent != name || rule.Action != action {
				continue
			}
			if priority := target.matchPriority(rule.Target); priority > best {
				best, allowed = priority, rule.Allow
			}
		}
		if best > 0 {
			return allowed
		}
	}
	return false
}

func audit(dir string, entry Decision) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "contact-actions.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(file).Encode(entry), file.Close())
}

func Decisions(since time.Time) ([]Decision, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	entries := []Decision{}
	file, err := os.Open(filepath.Join(dir, "contact-actions.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	for {
		var entry Decision
		if err := decoder.Decode(&entry); err != nil {
			if errors.Is(err, io.EOF) {
				return entries, nil
			}
			return nil, err
		}
		if !entry.Time.Before(since) {
			entries = append(entries, entry)
		}
	}
}

// ScopeError is safe to present across the approved gateway route.
type ScopeError struct{ Message string }

func (e *ScopeError) Error() string { return e.Message }

func Authorize(agent, action string, target Target, route string) error {
	if agent == "" {
		return nil
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	rules, policyErr := readRules(dir)
	// A session started without a name holds no rule, not even one for "*".
	allowed := policyErr == nil && !fleet.IsUnnamedAgent(agent) && allowTarget(rules, agent, action, target)
	entry := Decision{Time: time.Now().UTC(), Agent: agent, Action: action, Contact: target.ID, Decision: "refused", Route: route}
	if entry.Contact == "" {
		entry.Contact = target.Email
	}
	if allowed {
		entry.Decision = "allowed"
	}
	auditErr := audit(dir, entry)
	if allowed {
		if auditErr != nil {
			return fmt.Errorf("contacts: write owner audit log: %w", auditErr)
		}
		return nil
	}
	bellErr := ringOwner()
	if bellErr != nil {
		bellErr = fmt.Errorf("contacts: ring owner bell: %w", bellErr)
	}
	var refusal error
	switch {
	case policyErr != nil:
		refusal = fmt.Errorf("contacts: read owner scopes: %w", policyErr)
	case entry.Contact == "":
		refusal = errors.New("contacts: contact route is unavailable; run contacts sync and register it again")
	default:
		refusal = &ScopeError{Message: fmt.Sprintf("contacts: scope %q for %q refused on %q; owner can run bashy contacts scope allow -- %s %s %s",
			action, agent, entry.Contact, shellArg(agent), action, shellArg(entry.Contact))}
	}
	if auditErr != nil {
		auditErr = fmt.Errorf("contacts: write owner audit log: %w", auditErr)
	}
	return errors.Join(refusal, auditErr, bellErr)
}

func shellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func ringOwner() error {
	owner, err := user.Current()
	if err != nil {
		return err
	}
	return busevent.Publish(busevent.Notification{
		Principal: "contacts", To: owner.Username, Topic: "contacts.scope",
		Body: "A contact action was refused. See bashy contacts log.",
	})
}

// ParseSince accepts the same time window in both output formats.
func ParseSince(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	if duration, err := time.ParseDuration(value); err == nil && duration >= 0 {
		return time.Now().Add(-duration), nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("contacts: invalid --since %s (use a duration or RFC3339 timestamp)", strconv.Quote(value))
	}
	return at, nil
}
