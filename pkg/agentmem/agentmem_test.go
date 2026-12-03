// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/handoff"
)

func TestKey(t *testing.T) {
	slugs := make(map[string]string)
	for _, input := range []string{
		"role:steward", "role:conductor:776", "agent:muse-wonder", "agent:Muse-wonder",
		"role:conductor-776", "dm:alice:steward", "dm:alice:conductor:776",
		"dm:alice+work@example.com:steward",
	} {
		t.Run(input, func(t *testing.T) {
			key, err := ParseKey(input)
			if err != nil || key.String() != input {
				t.Fatalf("ParseKey(%q) = %v, %v", input, key, err)
			}
			slug := strings.ToLower(key.Slug())
			if !filepath.IsLocal(slug) || filepath.Base(slug) != slug || len(slug) > 255 {
				t.Fatalf("unsafe slug %q", slug)
			}
			if other, exists := slugs[slug]; exists {
				t.Fatalf("%q and %q share slug %q", input, other, slug)
			}
			slugs[slug] = input
		})
	}
	for _, input := range []string{
		"", "steward", "room:steward", "role:", "role::776", "role:conductor:",
		"role:../steward", "role:..", "role:bad\\key", "role:has space",
		"agent:foo:bar", "dm:alice", "dm::steward", "dm:alice:", "dm:alice:steward\n",
		"role:" + strings.Repeat("a", 255),
	} {
		if _, err := ParseKey(input); err == nil {
			t.Errorf("ParseKey(%q) succeeded", input)
		}
	}
}

func TestDefaultDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", "")
	t.Setenv("BASHY_AGENT_MEMORY_DIR", "")
	if got, want := DefaultDir(), filepath.Join(home, ".bashy", "agents"); got != want {
		t.Fatalf("DefaultDir = %q, want %q", got, want)
	}
	t.Setenv("BASHY_HOME", home)
	if got, want := DefaultDir(), filepath.Join(home, "agents"); got != want {
		t.Fatalf("DefaultDir = %q, want %q", got, want)
	}
	t.Setenv("BASHY_AGENT_MEMORY_DIR", home)
	if got := DefaultDir(); got != home {
		t.Fatalf("DefaultDir = %q, want %q", got, home)
	}
}

func TestStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agents")
	store := openStore(t, dir, "role:steward")
	if got, err := store.LoadIndex(); err != nil || !reflect.DeepEqual(got, Index{}) {
		t.Fatalf("empty index = %+v, %v", got, err)
	}
	if store.Notes() != "" {
		t.Fatal("new store has notes")
	}
	if err := store.AppendNote("first note", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendNote("second note", "bob"); err != nil {
		t.Fatal(err)
	}
	notes := store.Notes()
	entry := regexp.MustCompile(`(?m)^### \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z — alice$`)
	if !entry.MatchString(notes) || !strings.Contains(notes, "first note") ||
		strings.Index(notes, "first note") >= strings.Index(notes, "second note") {
		t.Fatalf("unexpected dated notes %q", notes)
	}
	want := strings.Repeat("n", maxNotesBytes)
	if err := store.ReplaceNotes(want); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendNote("overflow", "alice"); !errors.Is(err, ErrNotesFull) {
		t.Fatalf("AppendNote error = %v, want ErrNotesFull", err)
	}
	if err := store.ReplaceNotes(want + "x"); !errors.Is(err, ErrNotesFull) {
		t.Fatalf("ReplaceNotes error = %v, want ErrNotesFull", err)
	}
	if got := openStore(t, dir, "role:steward").Notes(); got != want {
		t.Fatalf("notes changed after rejected writes, length = %d", len(got))
	}

	index := Index{
		Rooms: []string{"old", "new"}, LatestHandoff: "handoff", SprintUUID: "sprint",
		UpdatedAt: time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC),
	}
	if err := store.SaveIndex(index); err != nil {
		t.Fatal(err)
	}
	if got, err := openStore(t, dir, "role:steward").LoadIndex(); err != nil || !reflect.DeepEqual(got, index) {
		t.Fatalf("LoadIndex = %+v, %v, want %+v", got, err, index)
	}

	if runtime.GOOS != "windows" {
		for path, want := range map[string]fs.FileMode{
			dir: 0o700, store.dir: 0o700,
			filepath.Join(dir, ".notes.lock"):   0o600,
			filepath.Join(store.dir, notesFile): 0o600,
			filepath.Join(store.dir, indexFile): 0o600,
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != want {
				t.Errorf("%s mode = %o, want %o", path, info.Mode().Perm(), want)
			}
		}
	}
}

func TestConcurrentAppend(t *testing.T) {
	dir := t.TempDir()
	const writers = 24
	var wg sync.WaitGroup
	failures := make(chan error, writers)
	for range writers {
		store := openStore(t, dir, "role:steward")
		wg.Go(func() {
			failures <- store.AppendNote("keep this entry", "alice")
		})
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	notes := openStore(t, dir, "role:steward").Notes()
	if count := strings.Count(notes, "keep this entry"); count != writers {
		t.Fatalf("retained %d out of %d concurrently appended notes", count, writers)
	}
}

type fakeSources struct {
	handoff func(id string) (string, string, error)
	sprint  func(uuid string) (string, error)
	room    func(id string, turns, maxBytes int) (string, error)
}

func (f fakeSources) HandoffBrief(id string) (string, string, error) {
	return f.handoff(id)
}
func (f fakeSources) SprintContinuity(uuid string) (string, error) {
	return f.sprint(uuid)
}
func (f fakeSources) RoomTail(id string, turns, maxBytes int) (string, error) {
	return f.room(id, turns, maxBytes)
}

func TestBrief(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir, "dm:alice:steward")
	other := openStore(t, dir, "role:steward")
	if err := other.ReplaceNotes("other key's notes"); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceNotes("private note"); err != nil {
		t.Fatal(err)
	}

	notesOnly := "## Notes\n\nprivate note\n\n"
	for _, src := range []Sources{nil, fakeSources{}} {
		if got, err := Brief(store, src); err != nil || got != notesOnly {
			t.Fatalf("Brief with missing pointers = %q, %v", got, err)
		}
	}

	if err := store.SaveIndex(Index{LatestHandoff: "h", SprintUUID: "s", Rooms: []string{"old", "new", "removed", ""}}); err != nil {
		t.Fatal(err)
	}
	src := fakeSources{
		handoff: func(id string) (string, string, error) {
			if id != "h" {
				t.Errorf("handoff ID = %q", id)
			}
			return "handoff text", "send update", nil
		},
		sprint: func(uuid string) (string, error) {
			if uuid != "s" {
				t.Errorf("sprint UUID = %q", uuid)
			}
			return "sprint text", nil
		},
		room: func(id string, turns, maxBytes int) (string, error) {
			if turns != 20 || maxBytes != 8<<10 {
				t.Errorf("RoomTail limits = %d, %d", turns, maxBytes)
			}
			switch id {
			case "removed":
				return "", fs.ErrNotExist
			case "new":
				return "room text", nil
			default:
				t.Fatalf("unexpected room %q", id)
				return "", nil
			}
		},
	}
	want := notesOnly + "## Latest handoff\n\nhandoff text\n\n**Next action**\n\nsend update\n\n" +
		"## Sprint continuity\n\nsprint text\n\n## Recent conversation\n\nroom text\n\n"
	if got, err := Brief(store, src); err != nil || got != want {
		t.Fatalf("Brief = %q, %v, want %q", got, err, want)
	}

	src = fakeSources{
		handoff: func(string) (string, string, error) { return "ignored", "ignored", fs.ErrNotExist },
		sprint:  func(string) (string, error) { return "ignored", fs.ErrNotExist },
		room:    func(string, int, int) (string, error) { return "ignored", fs.ErrNotExist },
	}
	if got, err := Brief(store, src); err != nil || got != notesOnly {
		t.Fatalf("Brief with stale pointers = %q, %v", got, err)
	}
	src.sprint = func(string) (string, error) { return "", fs.ErrPermission }
	if _, err := Brief(store, src); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Brief with unreadable sprint = %v", err)
	}
}

func TestBriefCaps(t *testing.T) {
	store := openStore(t, t.TempDir(), "role:steward")
	if err := store.SaveIndex(Index{Rooms: []string{"r"}, SprintUUID: "s", LatestHandoff: "h"}); err != nil {
		t.Fatal(err)
	}
	src := fakeSources{
		handoff: func(string) (string, string, error) { return "handoff text", "send update", nil },
		sprint:  func(string) (string, error) { return "", nil },
		room: func(string, int, int) (string, error) {
			return "oldest turn\n" + strings.Repeat("界", maxRoomBytes) + "\nnewest turn", nil
		},
	}
	brief, err := Brief(store, src)
	if err != nil {
		t.Fatal(err)
	}
	_, conversation, _ := strings.Cut(brief, "## Recent conversation\n\n")
	conversation = strings.TrimSuffix(conversation, "\n\n")
	if len(conversation) > maxRoomBytes || !utf8.ValidString(conversation) ||
		!strings.HasPrefix(conversation, trimmed) || !strings.HasSuffix(conversation, "newest turn") ||
		strings.Contains(conversation, "oldest turn") {
		t.Fatalf("incorrect conversation tail of %d bytes", len(conversation))
	}

	notes := strings.Repeat("n", maxNotesBytes)
	if err := store.ReplaceNotes(notes); err != nil {
		t.Fatal(err)
	}
	sprint := strings.Repeat("s", maxBriefBytes)
	src.sprint = func(string) (string, error) { return sprint, nil }
	brief, err = Brief(store, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(brief) > maxBriefBytes || !strings.Contains(brief, notes) ||
		!strings.Contains(brief, "send update") || !strings.Contains(brief, "## Sprint continuity\n\nsss") ||
		!strings.HasSuffix(brief, "[trimmed]\n\n## Recent conversation\n\n[trimmed]\n\n") {
		t.Fatalf("incorrect overall trimming at %d bytes", len(brief))
	}

	src.handoff = func(string) (string, string, error) {
		return strings.Repeat("h", maxBriefBytes), "send update", nil
	}
	brief, err = Brief(store, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(brief) > maxBriefBytes || !strings.Contains(brief, notes) ||
		!strings.Contains(brief, "[trimmed]\n\n**Next action**\n\nsend update") {
		t.Fatalf("incorrect oversized handoff trimming at %d bytes", len(brief))
	}
}

func TestHandoffSource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_HANDOFF_DIR", dir)
	record := &handoff.Record{ID: handoff.NewID(time.Now(), dir), Continuity: "continue", NextAction: "verify"}
	if _, err := handoff.Save(dir, record); err != nil {
		t.Fatal(err)
	}
	src := HandoffSource{}
	if continuity, next, err := src.HandoffBrief(record.ID); err != nil || continuity != "continue" || next != "verify" {
		t.Fatalf("HandoffBrief = %q, %q, %v", continuity, next, err)
	}
	if _, _, err := src.HandoffBrief("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("HandoffBrief missing record error = %v", err)
	}
	if _, _, err := src.HandoffBrief("../outside"); err == nil {
		t.Fatal("HandoffBrief accepted a path")
	}
}

func openStore(t *testing.T, dir, address string) *Store {
	t.Helper()
	key, err := ParseKey(address)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
