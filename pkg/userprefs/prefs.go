// Package userprefs stores and resolves one open preference record per person
// on their local computer.
package userprefs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/shape/state"
)

const (
	// SchemaVersion tags every JSON envelope emitted by userprefs.
	SchemaVersion = "bashy-user-prefs-v1"
	// DirEnv overrides the directory holding per-person preference records.
	DirEnv = "BASHY_PREFS_DIR"

	// Well-known preference names with standard forms.
	KeyLanguage     = "language"
	KeyTimeZone     = "time_zone"
	KeyWorkingHours = "working_hours"
	KeyQuietTime    = "quiet_time"

	// Provenance / how an entry was recorded.
	HowAsked   = "asked"
	HowNoticed = "noticed"
	HowAssumed = "assumed"
)

var wellKnownOrder = []string{KeyLanguage, KeyTimeZone, KeyWorkingHours, KeyQuietTime}

// Entry is one preference record item.
type Entry struct {
	Name  string    `json:"name"`
	Value string    `json:"value"`
	How   string    `json:"how"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitempty"`
}

// Record is the persisted per-person preference store.
type Record struct {
	SchemaVersion string           `json:"schema_version"`
	Person        string           `json:"person"`
	Entries       map[string]Entry `json:"entries"`
}

// ResolvedView is the full effective preference view including conservative
// assumed defaults for unset well-known entries.
type ResolvedView struct {
	SchemaVersion string  `json:"schema_version"`
	Person        string  `json:"person"`
	Entries       []Entry `json:"entries"`
}

// QuietWindow describes a daily quiet window in HH:MM local minutes,
// optionally restricted to specific weekdays.
type QuietWindow struct {
	Start     string
	End       string
	StartMin  int
	EndMin    int
	Days      [7]bool
	HasDays   bool
	Canonical string
	Off       bool
}

// Contains reports whether now falls inside the quiet window in now's location.
func (q QuietWindow) Contains(now time.Time) bool {
	if q.Off || q.StartMin == q.EndMin {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if !q.HasDays {
		if q.StartMin < q.EndMin {
			return m >= q.StartMin && m < q.EndMin
		}
		return m >= q.StartMin || m < q.EndMin
	}
	day := now.Weekday()
	if q.StartMin < q.EndMin {
		return q.Days[day] && m >= q.StartMin && m < q.EndMin
	}
	prev := (day + 6) % 7
	return (q.Days[day] && m >= q.StartMin) || (q.Days[prev] && m < q.EndMin)
}

// HostPerson returns the local OS account owner name (lowercased, PC\ stripped).
func HostPerson() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("prefs: resolve current user: %w", err)
	}
	name := strings.TrimSpace(u.Username)
	if idx := strings.LastIndexByte(name, '\\'); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", errors.New("prefs: empty user name")
	}
	return name, nil
}

// StoreDir returns the directory holding personal preference files.
func StoreDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(DirEnv)); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := state.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "prefs"), nil
}

func recordPaths(dir, person string) (dataPath, lockPath string) {
	slug := encodePerson(person)
	return filepath.Join(dir, slug+".json"), filepath.Join(dir, slug+".lock")
}

func encodePerson(person string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(person)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	prefix := b.String()
	if prefix == "" || prefix == "." || prefix == ".." {
		prefix = "person"
	}
	if len(prefix) > 24 {
		prefix = prefix[:24]
	}
	sum := sha256.Sum256([]byte(person))
	return prefix + "-" + hex.EncodeToString(sum[:8])
}

// Load reads the persisted preference record for person (or HostPerson when empty).
func Load(person string) (Record, error) {
	var err error
	if strings.TrimSpace(person) == "" {
		person, err = HostPerson()
		if err != nil {
			return Record{}, err
		}
	}
	dir, err := StoreDir()
	if err != nil {
		return Record{}, err
	}
	dataPath, _ := recordPaths(dir, person)
	b, err := os.ReadFile(dataPath)
	if errors.Is(err, os.ErrNotExist) {
		return Record{SchemaVersion: SchemaVersion, Person: person, Entries: map[string]Entry{}}, nil
	}
	if err != nil {
		return Record{}, fmt.Errorf("prefs: read record: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return Record{}, fmt.Errorf("prefs: decode record: %w", err)
	}
	if rec.SchemaVersion == "" {
		rec.SchemaVersion = SchemaVersion
	}
	if rec.Person == "" {
		rec.Person = person
	}
	if rec.Entries == nil {
		rec.Entries = map[string]Entry{}
	}
	rec.Entries = sanitizeEntries(rec.Entries)
	return rec, nil
}

// sanitizeEntries drops any stored entries whose name or well-known value fails
// the checked-form rules, so unchecked data is left out when read.
func sanitizeEntries(in map[string]Entry) map[string]Entry {
	out := make(map[string]Entry, len(in))
	for k, e := range in {
		key, err := NormalizeName(k)
		if err != nil {
			continue
		}
		if CheckSafety(key, e.Value, e.How) != nil {
			continue
		}
		if slices.Contains(wellKnownOrder, key) {
			canon, err := validateWellKnownValue(key, e.Value)
			if err != nil {
				continue
			}
			e.Value = canon
		}
		e.Name = key
		out[key] = e
	}
	return out
}

func saveRecord(dir string, rec Record) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("prefs: create store dir: %w", err)
	}
	_ = os.Chmod(dir, 0o700)
	dataPath, _ := recordPaths(dir, rec.Person)
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".prefs-*.tmp")
	if err != nil {
		return fmt.Errorf("prefs: create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dataPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// HostTimeZone returns the computer's IANA time zone, falling back to UTC.
func HostTimeZone() string {
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" && tz != "Local" {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, rest, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/"); ok && rest != "" {
			if _, lerr := time.LoadLocation(rest); lerr == nil {
				return rest
			}
		}
	}
	if name := time.Local.String(); name != "" && name != "Local" {
		if _, err := time.LoadLocation(name); err == nil {
			return name
		}
	}
	return "UTC"
}

// HostLanguage returns the computer's language from locale environment variables, else "en".
func HostLanguage() string {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG", "LANGUAGE"} {
		val := strings.TrimSpace(os.Getenv(key))
		if val == "" {
			continue
		}
		if first, _, ok := strings.Cut(val, ":"); ok {
			val = first
		}
		if base, _, ok := strings.Cut(val, "."); ok {
			val = base
		}
		if base, _, ok := strings.Cut(val, "@"); ok {
			val = base
		}
		val = strings.TrimSpace(val)
		if val == "" || strings.EqualFold(val, "C") || strings.EqualFold(val, "POSIX") {
			continue
		}
		val = strings.ReplaceAll(val, "_", "-")
		if canon, err := validateLanguage(val); err == nil {
			return canon
		}
	}
	return "en"
}

func assumedEntry(key string) Entry {
	switch key {
	case KeyLanguage:
		return Entry{Name: KeyLanguage, Value: HostLanguage(), How: HowAssumed, By: "system"}
	case KeyTimeZone:
		return Entry{Name: KeyTimeZone, Value: HostTimeZone(), How: HowAssumed, By: "system"}
	case KeyQuietTime:
		return Entry{Name: KeyQuietTime, Value: "22:00-07:00", How: HowAssumed, By: "system"}
	case KeyWorkingHours:
		return Entry{Name: KeyWorkingHours, Value: "Mon-Fri 09:00-17:00", How: HowAssumed, By: "system"}
	default:
		return Entry{Name: key, How: HowAssumed, By: "system"}
	}
}

// Resolve returns the full ordered view (well-known defaults marked assumed,
// followed by any custom saved entries sorted by name).
func Resolve(person string) (ResolvedView, error) {
	rec, err := Load(person)
	if err != nil {
		return ResolvedView{}, err
	}
	out := ResolvedView{
		SchemaVersion: SchemaVersion,
		Person:        rec.Person,
		Entries:       make([]Entry, 0, len(wellKnownOrder)+len(rec.Entries)),
	}
	seen := make(map[string]bool, len(wellKnownOrder))
	for _, key := range wellKnownOrder {
		seen[key] = true
		if e, ok := rec.Entries[key]; ok {
			out.Entries = append(out.Entries, e)
		} else {
			out.Entries = append(out.Entries, assumedEntry(key))
		}
	}
	var custom []string
	for k := range rec.Entries {
		if !seen[k] {
			custom = append(custom, k)
		}
	}
	sort.Strings(custom)
	for _, k := range custom {
		out.Entries = append(out.Entries, rec.Entries[k])
	}
	return out, nil
}

// Get looks up a single preference (including assumed well-known defaults).
func Get(person, rawName string) (Entry, bool, error) {
	key, err := NormalizeName(rawName)
	if err != nil {
		return Entry{}, false, err
	}
	rec, err := Load(person)
	if err != nil {
		return Entry{}, false, err
	}
	if e, ok := rec.Entries[key]; ok {
		return e, true, nil
	}
	if slices.Contains(wellKnownOrder, key) {
		return assumedEntry(key), true, nil
	}
	return Entry{}, false, nil
}

// FormatHow formats the provenance of an entry for human and prompt display:
// agent-written entries are marked "noted by AGENT", never "asked".
func FormatHow(e Entry) string {
	switch e.How {
	case HowNoticed:
		if e.By != "" {
			return "noted by " + e.By
		}
		return "noted"
	case HowAsked:
		return HowAsked
	default:
		return HowAssumed
	}
}

// SetOptions configures a preference write.
type SetOptions struct {
	Person      string
	Name        string
	Value       string
	Noticed     bool
	Source      string // origin of the preference, e.g. "person" (default)
	By          string // who recorded it
	CallerHuman string // verified signed-in owner from a host web page (never CLI/env)
	Now         time.Time
}

// SetResult describes the outcome of Set.
type SetResult struct {
	Entry  Entry  `json:"entry"`
	Notice string `json:"notice,omitempty"`
}

// Set validates and persists one preference entry.
func Set(opt SetOptions) (SetResult, error) {
	if err := ValidateSource(opt.Source); err != nil {
		return SetResult{}, err
	}
	key, err := NormalizeName(opt.Name)
	if err != nil {
		return SetResult{}, err
	}

	person := strings.TrimSpace(opt.Person)
	if person == "" {
		person, err = HostPerson()
		if err != nil {
			return SetResult{}, err
		}
	}

	isPerson, agent, err := ask.ProvenPreferenceCaller(person, opt.CallerHuman)
	if err != nil {
		return SetResult{}, err
	}

	val := strings.TrimSpace(opt.Value)
	how := HowAsked
	by := strings.TrimSpace(opt.By)
	if !isPerson {
		how = HowNoticed
		by = agent
	} else {
		if opt.Noticed {
			how = HowNoticed
		}
		if by == "" {
			by = person
		}
	}
	if err := CheckSafety(key, val, how); err != nil {
		return SetResult{}, err
	}
	normalizedVal, err := validateWellKnownValue(key, val)
	if err != nil {
		return SetResult{}, err
	}
	val = normalizedVal

	now := opt.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	dir, err := StoreDir()
	if err != nil {
		return SetResult{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SetResult{}, fmt.Errorf("prefs: create store dir: %w", err)
	}
	_, lockPath := recordPaths(dir, person)
	lock, err := lockfile.TryAcquire(lockPath, lockfile.Holder{})
	if err != nil {
		return SetResult{}, err
	}
	defer lock.Release()

	rec, err := Load(person)
	if err != nil {
		return SetResult{}, err
	}
	if existing, ok := rec.Entries[key]; ok && how == HowNoticed && existing.How == HowAsked {
		return SetResult{}, fmt.Errorf("prefs: %q was asked for by the person and cannot be replaced by a noticed preference", key)
	}
	entry := Entry{
		Name:  key,
		Value: val,
		How:   how,
		By:    by,
		At:    now.UTC(),
	}
	rec.Entries[key] = entry
	if err := saveRecord(dir, rec); err != nil {
		return SetResult{}, err
	}
	res := SetResult{Entry: entry}
	if how == HowNoticed {
		res.Notice = fmt.Sprintf("Noted: %s (%s). Say 'forget that' to undo.", val, FormatHow(entry))
	}
	return res, nil
}

// Forget removes a saved preference entry (reverting well-known ones to assumed).
func Forget(person, rawName string) (bool, string, error) {
	key, err := NormalizeName(rawName)
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(person) == "" {
		person, err = HostPerson()
		if err != nil {
			return false, "", err
		}
	}
	dir, err := StoreDir()
	if err != nil {
		return false, "", err
	}
	_, lockPath := recordPaths(dir, person)
	if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) {
		return false, key, nil
	}
	lock, err := lockfile.TryAcquire(lockPath, lockfile.Holder{})
	if err != nil {
		return false, key, err
	}
	defer lock.Release()

	rec, err := Load(person)
	if err != nil {
		return false, key, err
	}
	if _, ok := rec.Entries[key]; !ok {
		return false, key, nil
	}
	delete(rec.Entries, key)
	if err := saveRecord(dir, rec); err != nil {
		return false, key, err
	}
	return true, key, nil
}

// ParseQuietTime parses checked quiet-time strings ("22:00-07:00",
// "Mon-Fri 22:00-07:00", or "off").
func ParseQuietTime(val string) (QuietWindow, error) {
	trimmed := strings.TrimSpace(val)
	switch strings.ToLower(trimmed) {
	case "off", "none", "disabled":
		return QuietWindow{Canonical: "off", Off: true}, nil
	}
	start, end, startMin, endMin, days, hasDays, canonical, err := parseSchedule(trimmed)
	if err != nil {
		return QuietWindow{}, fmt.Errorf("prefs: invalid quiet_time %q (expected HH:MM-HH:MM with optional weekdays, e.g. \"22:00-07:00\" or \"Mon-Fri 22:00-07:00\", or \"off\"): %w", val, err)
	}
	return QuietWindow{
		Start:     start,
		End:       end,
		StartMin:  startMin,
		EndMin:    endMin,
		Days:      days,
		HasDays:   hasDays,
		Canonical: canonical,
	}, nil
}

// ConfiguredQuietWindow returns the quiet window only when the person set
// quiet_time explicitly in their record (an assumed quiet time never silences).
func ConfiguredQuietWindow(person string) (QuietWindow, string, bool, error) {
	rec, err := Load(person)
	if err != nil {
		return QuietWindow{}, "", false, err
	}
	e, ok := rec.Entries[KeyQuietTime]
	if !ok || e.How != HowAsked {
		return QuietWindow{Off: true}, HostTimeZone(), false, nil
	}
	qw, err := ParseQuietTime(e.Value)
	if err != nil {
		return QuietWindow{}, "", false, err
	}
	tzVal := HostTimeZone()
	if tz, ok := rec.Entries[KeyTimeZone]; ok && tz.Value != "" {
		tzVal = tz.Value
	}
	return qw, tzVal, true, nil
}

// EffectiveQuietWindow returns the person's effective quiet window and IANA time zone.
// When the person has not set quiet_time (it is only assumed), Off is true so
// an assumed quiet time never silences alerts.
func EffectiveQuietWindow(person string) (QuietWindow, string, error) {
	qw, tzVal, set, err := ConfiguredQuietWindow(person)
	if err != nil {
		return QuietWindow{}, "", err
	}
	if !set {
		return QuietWindow{Off: true}, tzVal, nil
	}
	return qw, tzVal, nil
}

// InQuietTime reports whether now falls inside the quiet time the person
// explicitly set (evaluated in their saved time zone, honoring weekdays and
// overnight windows). set is false when the person has not set quiet_time.
func InQuietTime(person string, now time.Time) (quiet bool, set bool, err error) {
	qw, tzVal, set, err := ConfiguredQuietWindow(person)
	if err != nil || !set {
		return false, false, err
	}
	if qw.Off {
		return false, true, nil
	}
	loc, lerr := time.LoadLocation(tzVal)
	if lerr != nil || loc == nil {
		loc = time.Local
	}
	return qw.Contains(now.In(loc)), true, nil
}

func validateWellKnownValue(key, val string) (string, error) {
	switch key {
	case KeyTimeZone:
		return validateTimeZone(val)
	case KeyQuietTime:
		qw, err := ParseQuietTime(val)
		if err != nil {
			return "", err
		}
		if qw.Off {
			return "off", nil
		}
		return qw.Canonical, nil
	case KeyWorkingHours:
		_, _, _, _, _, _, canonical, err := parseSchedule(val)
		if err != nil {
			return "", fmt.Errorf("prefs: invalid working_hours %q (expected HH:MM-HH:MM and optional weekdays, e.g. \"Mon-Fri 09:00-17:00\"): %w", val, err)
		}
		return canonical, nil
	case KeyLanguage:
		return validateLanguage(val)
	default:
		return val, nil
	}
}
