package secrets

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/src/home"
	"github.com/spf13/cobra"
)

// RegisterStewardLookup connects the host seat authority without making the
// vault client depend on the agent runtime (which itself uses secrets).
func RegisterStewardLookup(lookup func(agent, instance string) bool) { holdsSteward = lookup }

var harnessMarkers func() []string

// RegisterHarnessMarkers supplies the fleet catalog markers for recognizing unattended agent tools.
func RegisterHarnessMarkers(markers func() []string) { harnessMarkers = markers }

var holdsSteward = func(string, string) bool { return false }

type destination struct {
	agent    string
	instance string
	attended bool
	worker   bool
}

func session(env []string, in io.Reader) destination {
	var principal, nick, instance, other string
	markers := []string{"BASHY_AGENT_BINDING"}
	if harnessMarkers != nil {
		markers = append(markers, harnessMarkers()...)
	}
	agentMarked := false
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if v != "" && slices.Contains(markers, k) {
			agentMarked = true
		}
		switch k {
		case "BASHY_PRINCIPAL":
			principal = v
		case "BASHY_AGENT", "WEAVE_AGENT":
			if v != "" {
				other = v
			}
		case "BASHY_AGENT_ID":
			nick = v
		case "BASHY_INSTANCE", "BASHY_INSTANCE_UUID":
			if v != "" {
				instance = v
			}
		}
	}
	if strings.HasPrefix(principal, agentPrincipalPrefix) {
		return destination{agent: strings.TrimPrefix(principal, agentPrincipalPrefix), instance: strings.TrimPrefix(instance, "instance/")}
	}
	if nick != "" {
		return destination{agent: nick, instance: strings.TrimPrefix(instance, "instance/")}
	}
	if instance != "" {
		return destination{agent: strings.TrimPrefix(instance, "instance/")}
	}
	if other != "" {
		return destination{agent: other}
	}
	if agentMarked {
		return destination{worker: true}
	}
	return destination{attended: revealInteractive(in)}
}

type levels map[string]string

func levelPath() string { return filepath.Join(home.Home(), "secrets", "levels.json") }
func readLevels() (levels, error) {
	b, err := os.ReadFile(levelPath())
	m := levels{}
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil || m == nil {
		return nil, fmt.Errorf("cannot read secret levels; repair %s and retry", levelPath())
	}
	for _, v := range m {
		if v != "owner" && v != "steward" {
			return nil, fmt.Errorf("unknown secret level; repair %s using owner or steward", levelPath())
		}
	}
	return m, nil
}
func (m levels) authorize(name string, d destination) error {
	if m[name] != "steward" || d.attended || (d.agent != "" && holdsSteward(d.agent, d.instance)) {
		return nil
	}
	return fmt.Errorf("secret %q requires the steward or the person; ask through bashy ask or the chain of command", name)
}
func (m levels) withheld(bindings []binding, d destination) map[string]error {
	blocked := map[string]error{}
	for name := range m {
		if e := m.authorize(name, d); e != nil {
			blocked[name] = e
		}
	}
	for _, b := range bindings {
		if b.isRef && blocked[b.ref] != nil {
			blocked[b.local] = blocked[b.ref]
		}
	}
	return blocked
}
func cleanEnv(env []string, blocked map[string]error) []string {
	if len(blocked) == 0 {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if blocked[k] == nil {
			out = append(out, kv)
		}
	}
	return out
}
func levelLock() (*lockfile.Lock, error) {
	dir := filepath.Dir(levelPath())
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return lockfile.AcquireWithin(filepath.Join(dir, "levels.lock"), 10*time.Second, lockfile.Holder{Name: "secret", Intent: "update secret levels or rendered cache"})
}
func setLevel(name, level string) error {
	lock, err := levelLock()
	if err != nil {
		return err
	}
	defer lock.Release()
	m, err := readLevels()
	if err != nil {
		return err
	}
	if level == "owner" {
		delete(m, name)
	} else {
		m[name] = level
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(levelPath()), ".levels-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = invalidateCache(); err != nil {
		return err
	}
	return os.Rename(f.Name(), levelPath())
}
func newLevelCmd() *cobra.Command {
	return &cobra.Command{Use: "level NAME [steward|owner]", Short: "Show or set a local secret level", Args: cobra.RangeArgs(1, 2), RunE: func(c *cobra.Command, args []string) error {
		name := args[0]
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("missing secret name; supply NAME")
		}
		if len(args) == 2 {
			if err := (levels{name: "steward"}).authorize(name, session(os.Environ(), c.InOrStdin())); err != nil {
				return err
			}
			if args[1] != "owner" && args[1] != "steward" {
				return fmt.Errorf("invalid level for %q; choose owner or steward", name)
			}
			if err := setLevel(name, args[1]); err != nil {
				return fmt.Errorf("cannot set level for %q: %w; check local file access and retry", name, err)
			}
			return nil
		}
		m, err := readLevels()
		if err != nil {
			return err
		}
		level := m[name]
		if level == "" {
			level = "owner"
		}
		fmt.Fprintln(c.OutOrStdout(), level)
		return nil
	}}
}

// A restricted host accepts only caches rendered against the same local
// levels and template. Old exports carry no vault-name provenance.
func cacheHeader(m levels, bindings []binding) string {
	if len(m) == 0 {
		return ""
	}
	b, _ := json.Marshal(m)
	h := sha256.New()
	h.Write(b)
	for _, v := range bindings {
		fmt.Fprintf(h, "%q %q %t\n", v.local, v.ref, v.isRef)
	}
	return fmt.Sprintf("# bashy secret levels %x\n", h.Sum(nil))
}

func filterBindings(bs []binding, blocked map[string]error, w io.Writer) []binding {
	var out []binding
	for _, b := range bs {
		if err := blocked[b.local]; err != nil {
			fmt.Fprintln(w, err)
			continue
		}
		out = append(out, b)
	}
	return out
}
