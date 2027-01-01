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
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/qiangli/coreutils/pkg/lockfile"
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

// QuietWindow describes a daily quiet window in HH:MM local minutes.
type QuietWindow struct {
	Start    string
	End      string
	StartMin int
	EndMin   int
	Off      bool
}

// Contains reports whether now falls inside the quiet window in now's location.
func (q QuietWindow) Contains(now time.Time) bool {
	if q.Off || q.StartMin == q.EndMin {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if q.StartMin < q.EndMin {
		return m >= q.StartMin && m < q.EndMin
	}
	return m >= q.StartMin || m < q.EndMin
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
	return rec, nil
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
		return strings.ReplaceAll(val, "_", "-")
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
		return Entry{Name: KeyQuietTime, Value: "22:00 to 07:00, every day", How: HowAssumed, By: "system"}
	case KeyWorkingHours:
		return Entry{Name: KeyWorkingHours, Value: "Monday to Friday, 09:00 to 17:00", How: HowAssumed, By: "system"}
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

// SetOptions configures a preference write.
type SetOptions struct {
	Person  string
	Name    string
	Value   string
	Noticed bool
	Source  string // origin of the preference, e.g. "person" (default)
	By      string // who recorded it
	Now     time.Time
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
	val := strings.TrimSpace(opt.Value)
	how := HowAsked
	if opt.Noticed {
		how = HowNoticed
	}
	if err := CheckSafety(key, val, how); err != nil {
		return SetResult{}, err
	}
	normalizedVal, err := validateWellKnownValue(key, val)
	if err != nil {
		return SetResult{}, err
	}
	val = normalizedVal

	person := strings.TrimSpace(opt.Person)
	if person == "" {
		person, err = HostPerson()
		if err != nil {
			return SetResult{}, err
		}
	}
	by := strings.TrimSpace(opt.By)
	if by == "" {
		by = person
	}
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
		res.Notice = fmt.Sprintf("Noted: %s. Say 'forget that' to undo.", val)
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

var hhmmRe = regexp.MustCompile(`\b([01]?\d|2[0-3]):([0-5]\d)\b`)

// ParseQuietTime parses standard quiet-time strings ("22:00-07:00",
// "22:00 to 07:00, every day", or "off").
func ParseQuietTime(val string) (QuietWindow, error) {
	trimmed := strings.TrimSpace(val)
	switch strings.ToLower(trimmed) {
	case "off", "none", "disabled":
		return QuietWindow{Off: true}, nil
	}
	matches := hhmmRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) != 2 {
		return QuietWindow{}, fmt.Errorf("prefs: quiet_time must be HH:MM-HH:MM (or \"22:00 to 07:00\") or \"off\", got %q", val)
	}
	sH, _ := strconv.Atoi(matches[0][1])
	sM, _ := strconv.Atoi(matches[0][2])
	eH, _ := strconv.Atoi(matches[1][1])
	eM, _ := strconv.Atoi(matches[1][2])
	startMin := sH*60 + sM
	endMin := eH*60 + eM
	if startMin == endMin {
		return QuietWindow{}, fmt.Errorf("prefs: quiet_time start and end must differ (use \"off\" to disable)")
	}
	return QuietWindow{
		Start:    fmt.Sprintf("%02d:%02d", sH, sM),
		End:      fmt.Sprintf("%02d:%02d", eH, eM),
		StartMin: startMin,
		EndMin:   endMin,
	}, nil
}

// EffectiveQuietWindow returns the person's effective quiet window and IANA time zone.
func EffectiveQuietWindow(person string) (QuietWindow, string, error) {
	view, err := Resolve(person)
	if err != nil {
		return QuietWindow{}, "", err
	}
	var quietVal, tzVal string
	for _, e := range view.Entries {
		switch e.Name {
		case KeyQuietTime:
			quietVal = e.Value
		case KeyTimeZone:
			tzVal = e.Value
		}
	}
	qw, err := ParseQuietTime(quietVal)
	if err != nil {
		return QuietWindow{}, "", err
	}
	if tzVal == "" {
		tzVal = HostTimeZone()
	}
	return qw, tzVal, nil
}

func validateWellKnownValue(key, val string) (string, error) {
	switch key {
	case KeyTimeZone:
		if strings.EqualFold(val, "auto") || strings.EqualFold(val, "local") {
			return "", errors.New("prefs: use `bashy prefs forget time_zone` to follow the computer's time zone automatically")
		}
		loc, err := time.LoadLocation(val)
		if err != nil {
			return "", fmt.Errorf("prefs: invalid time_zone %q (see `bashy tz list`): %w", val, err)
		}
		return loc.String(), nil
	case KeyQuietTime:
		qw, err := ParseQuietTime(val)
		if err != nil {
			return "", err
		}
		if qw.Off {
			return "off", nil
		}
		return val, nil
	case KeyWorkingHours:
		matches := hhmmRe.FindAllStringSubmatch(val, -1)
		if len(matches) < 2 {
			return "", fmt.Errorf("prefs: working_hours must include start and end HH:MM times (e.g. \"Monday to Friday, 09:00 to 17:00\"), got %q", val)
		}
		return val, nil
	case KeyLanguage:
		for _, r := range val {
			if unicode.IsControl(r) {
				return "", fmt.Errorf("prefs: language contains invalid control characters")
			}
		}
		return val, nil
	default:
		return val, nil
	}
}
