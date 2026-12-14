package coord

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Hold is a host-local measurement of a named, exclusive claim. Never
// serialize the Claim itself here: it includes intent, members and paths.
type Hold struct {
	Resource string        `json:"resource"`
	Holder   string        `json:"holder"`
	Start    time.Time     `json:"start"`
	End      time.Time     `json:"end"`
	Wait     time.Duration `json:"wait_ns"`
	Active   bool          `json:"active,omitempty"`
}

const holdLimit = 512

var privateLabel = regexp.MustCompile(`(?i)sk[-_]|gh[ops]_|github_pat_|xox[bp]-|akia|glpat-|hf_|token|password|secret|bearer`)

func holdLabel(s string) string {
	if len(s) > 64 || !validKindToken(s) || privateLabel.MatchString(s) {
		return "anon-" + resourceKey(s)[:16]
	}
	return s
}

func measuredHold(c *Claim, end time.Time) (Hold, bool) {
	if c.Resource == "" || c.Mode == ModeAnnounce || c.AcquiredAt.IsZero() {
		return Hold{}, false
	}
	active := c.Live(end)
	if c.Mode != ModeAttached && !c.Heartbeat.IsZero() && c.ttl() > 0 {
		if expiry := c.Heartbeat.Add(c.ttl()); end.After(expiry) {
			end = expiry
		}
	}
	if !end.After(c.AcquiredAt) {
		return Hold{}, false
	}
	ref := c.Address()
	return Hold{Resource: holdLabel(ref.Kind) + ":" + holdLabel(ref.Name), Holder: holdLabel(c.Holder.Name), Start: c.AcquiredAt, End: end, Wait: c.QueueWait, Active: active}, true
}

// The non-json suffix keeps the history out of listFiles. Both access
// paths run under claims.lock. Recording is best effort after commit:
// failure to save a sample must never roll back a release.
func (f fileBackend) readHolds() ([]Hold, error) {
	file, err := os.Open(filepath.Join(f.dir, "holds.history"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var rows []Hold
	if err := json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&rows); err != nil {
		return nil, fmt.Errorf("claim hold history: %w", err)
	}
	return rows, nil
}

func (f fileBackend) recordHold(c *Claim, end time.Time) {
	h, ok := measuredHold(c, end)
	if !ok {
		return
	}
	h.Active = false
	rows, err := f.readHolds()
	if err != nil {
		return
	}
	rows = append(rows, h)
	b, err := json.Marshal(rows[max(0, len(rows)-holdLimit):])
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(f.dir, "holds-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if tmp.Close() == nil && err == nil {
		_ = os.Rename(tmp.Name(), filepath.Join(f.dir, "holds.history"))
	}
}

// HoldHistory returns the last 512 completed holds plus the ledger's
// current measurements as one consistent snapshot.
func HoldHistory(dir string) ([]Hold, time.Time, error) {
	var rows []Hold
	var now time.Time
	err := withDirLock(dir, func() error {
		var err error
		rows, err = fileBackend{dir}.readHolds()
		if err != nil {
			return err
		}
		claims, err := listFiles(dir)
		if err != nil {
			return err
		}
		now = time.Now().UTC()
		for _, c := range claims {
			if h, ok := measuredHold(c, now); ok {
				rows = append(rows, h)
			}
		}
		return nil
	})
	return rows, now, err
}
