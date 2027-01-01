package throttle

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Cooldowns is the existing weave cooldown format, also used for named
// one-shot agents. Keys are tool names in a weave queue and agent names in
// the host-wide chat store.
type Cooldowns struct {
	Tools  map[string]string `json:"tools"`
	Causes map[string]string `json:"causes,omitempty"`
}

// Load tolerates missing or damaged cooldown files, as weave always has.
func Load(dir, filename string) Cooldowns {
	empty := Cooldowns{Tools: map[string]string{}}
	b, err := os.ReadFile(filepath.Join(dir, filename))
	if err != nil {
		return empty
	}
	var parsed Cooldowns
	if json.Unmarshal(b, &parsed) != nil || parsed.Tools == nil {
		return empty
	}
	return parsed
}

// Save replaces a cooldown file after its caller has taken its update lock.
func Save(dir, filename string, tc Cooldowns) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, filename)
	tmp, err := os.CreateTemp(dir, ".cooldowns-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Extend applies a reset without shortening a previously recorded pause.
func Extend(tc *Cooldowns, key string, until time.Time, cause string) {
	if tc.Tools == nil {
		tc.Tools = map[string]string{}
	}
	if old, err := time.Parse(time.RFC3339, tc.Tools[key]); err == nil && old.After(until) {
		return
	}
	tc.Tools[key] = until.UTC().Format(time.RFC3339)
	if tc.Causes == nil {
		tc.Causes = map[string]string{}
	}
	if cause == "" {
		delete(tc.Causes, key)
	} else {
		tc.Causes[key] = cause
	}
}
