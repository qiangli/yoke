package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

// The hub writes a post to several named seats as a room message and keeps its
// readers beside it. Only their bashy may file it.
func TestStoreIntakeFilesOnlyForTheReaders(t *testing.T) {
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	fleettest.Ring(t)
	useBuffer(t, nil)
	store := filepath.Join(t.TempDir(), "room.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=discussion", store).CombinedOutput(); err != nil {
		t.Fatalf("init bare store: %v %s", err, out)
	}
	ctx := context.Background()
	const room = "git-room-four"
	members := []string{"a", "b", "c", "d"}
	var seats []string
	for _, m := range members {
		seats = append(seats, "seat"+m+"@host"+m, "human@p-"+m)
	}
	type post struct {
		id      string
		readers []string
		filedBy []string // member a is the sender of every post
		to      string   // one named seat, as the hub or a bashy writes it
		bashy   bool     // a bashy's own envelope, which has no readers file
	}
	posts := []post{
		{"to-agents", []string{"seatb@hostb", "seatc@hostc"}, []string{"a", "b", "c"}, "", false},
		{"to-people", []string{"human@p-c", "human@p-d"}, []string{"a", "c", "d"}, "", false},
		{"with-sender", []string{"seatb@hostb", "human@p-a"}, []string{"a", "b"}, "", false},
		{"to-all", seats, members, "", false},
		{"to-one-page", []string{"seatb@hostb"}, []string{"a", "b"}, "seatb@hostb", false},
		{"to-one-bashy", nil, []string{"a", "c"}, "seatc@hostc", true},
		{"to-one-person", []string{"human@p-d"}, []string{"a", "d"}, "human@p-d", false},
		{"to-one-account-seat", nil, []string{"a", "b"}, "web@p-b", true},
		{"to-own-seat", []string{"human@p-a"}, []string{"a"}, "human@p-a", false},
	}
	for i, p := range posts {
		// The shape the hub writes, message and readers.
		msg := fmt.Sprintf(`{"id":%q,"room_id":%q,"from":"human@p-a","to":%q,"kind":"message","body":%q,"at":"2026-01-01T00:00:0%dZ"}`, p.id, room, p.to, p.id, i)
		if p.bashy {
			msg = strings.TrimSuffix(msg, "}") + `,"topic":"four","roster":["seata@hosta","seatc@hostc","human@p-a"]}`
		}
		readers, err := json.Marshal(p.readers)
		if err != nil {
			t.Fatal(err)
		}
		if p.readers != nil {
			if err := feed.PutStoreFile(ctx, store, "rooms/"+room+"/.recipients/"+p.id+".json", readers); err != nil {
				t.Fatal(err)
			}
		}
		if err := feed.PutStoreFile(ctx, store, "rooms/"+room+"/msg/"+p.id+".json", []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { SharedStorageAddresses = prev })
	for _, m := range members {
		t.Run(m, func(t *testing.T) {
			// One member's bashy: its own pairing, profile and rooms.
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/profile" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"id":"p-%s","cards":{}}`, m)
			}))
			t.Cleanup(hub.Close)
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			t.Setenv("BASHY_HOME", t.TempDir())
			t.Setenv("BASHY_MEET_DIR", t.TempDir())
			if err := os.Mkdir(filepath.Join(config, "outpost"), 0o700); err != nil {
				t.Fatal(err)
			}
			pairing := fmt.Sprintf(`{"cloudbox":{"host":"host%s","portal_url":%q,"token":"fixture"}}`, m, hub.URL)
			if err := os.WriteFile(filepath.Join(config, "outpost", "agent.json"), []byte(pairing), 0o600); err != nil {
				t.Fatal(err)
			}
			st := &State{ID: room, Topic: room, Participants: seats, Board: true, Shared: true,
				Storage: store, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
			if err := st.save(); err != nil {
				t.Fatal(err)
			}
			intake, err := DeliverSharedStorage(ctx)
			if err != nil || len(intake.Held) != 0 {
				t.Fatalf("intake = %+v err=%v", intake, err)
			}
			events, err := readRoomTranscript(room)
			if err != nil {
				t.Fatal(err)
			}
			var got, want []string
			for _, e := range events {
				got = append(got, strings.TrimSpace(e.Text))
			}
			// A post to several seats is a room message; one seat stays named.
			for _, e := range events {
				i := slices.IndexFunc(posts, func(p post) bool { return p.id == strings.TrimSpace(e.Text) })
				if i >= 0 && (e.To == "") != (posts[i].to == "") {
					t.Errorf("post %q filed with addressee %q, want %q", e.Text, e.To, posts[i].to)
				}
			}
			for _, p := range posts {
				if slices.Contains(p.filedBy, m) {
					want = append(want, p.id)
				}
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("member %s filed %v, want %v", m, got, want)
			}
		})
	}
}

// When the paired profile cannot be read during a store intake pass, any post
// whose audience might include an account seat of this profile (not only
// human@) stays pending without blocking later posts or growing held/error
// reports without limit, and is filed once when the profile is readable again.
func TestStoreIntakeProfileOutageHoldsAndDeliversOnce(t *testing.T) {
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	fleettest.Ring(t)
	useBuffer(t, nil)

	ctx := context.Background()
	const room = "git-room-outage"
	roster := []string{
		"seata@hosta", "human@p-a",
		"seatb@hostb", "human@p-b", "agent@p-b", "web@p-b",
		"seatc@hostc", "human@p-c", "agent@p-c", "web@p-c",
		"seatd@hostd", "human@p-d",
	}
	type post struct {
		id      string
		from    string
		to      string
		readers []string
		bashy   bool
	}
	posts := []post{
		// Reviewer's P1 case: one-seat bashy envelope to a non-human account seat.
		{id: "01-to-web-bashy", from: "human@p-a", to: "web@p-b", bashy: true},
		// Other reader kinds that depend on profile.ID:
		{id: "02-to-agent-bashy", from: "human@p-a", to: "agent@p-b", bashy: true},
		{id: "03-to-agent-hub", from: "human@p-a", to: "agent@p-b", readers: []string{"agent@p-b"}},
		{id: "04-to-human-hub", from: "human@p-a", to: "human@p-b", readers: []string{"human@p-b"}},
		{id: "05-to-several-agent", from: "human@p-a", readers: []string{"agent@p-b", "seatc@hostc"}},
		{id: "06-from-account-seat", from: "agent@p-b", to: "seatc@hostc", bashy: true},
		// Posts not for member b: must never be filed.
		{id: "07-other-account", from: "human@p-a", to: "web@p-c", bashy: true},
		{id: "08-other-host", from: "human@p-a", to: "seatc@hostc", bashy: true},
		{id: "09-other-several", from: "human@p-a", readers: []string{"agent@p-c", "human@p-d"}},
		// Empty readers with unqualified sender: surely not ours even during outage.
		{id: "10-no-qualified-readers", from: "alice", readers: []string{}},
		// Later posts that do not need the profile: must not be blocked by held posts.
		{id: "11-to-local-host", from: "human@p-a", to: "seatb@hostb", bashy: true},
		{id: "12-to-whole-room", from: "human@p-a", bashy: true},
	}
	wantAll := []string{
		"01-to-web-bashy",
		"02-to-agent-bashy",
		"03-to-agent-hub",
		"04-to-human-hub",
		"05-to-several-agent",
		"06-from-account-seat",
		"11-to-local-host",
		"12-to-whole-room",
	}

	makeStore := func(t *testing.T, items []post) string {
		t.Helper()
		store := filepath.Join(t.TempDir(), "room.git")
		if out, err := exec.Command("git", "init", "--bare", "--initial-branch=discussion", store).CombinedOutput(); err != nil {
			t.Fatalf("init bare store: %v %s", err, out)
		}
		rosterJSON, err := json.Marshal(roster)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range items {
			msg := fmt.Sprintf(`{"id":%q,"room_id":%q,"from":%q,"to":%q,"kind":"message","body":%q,"at":"2026-01-01T00:00:%02dZ"}`,
				p.id, room, p.from, p.to, p.id, i)
			if p.bashy {
				msg = strings.TrimSuffix(msg, "}") + fmt.Sprintf(`,"topic":"outage","roster":%s}`, rosterJSON)
			}
			if p.readers != nil {
				readers, err := json.Marshal(p.readers)
				if err != nil {
					t.Fatal(err)
				}
				if err := feed.PutStoreFile(ctx, store, "rooms/"+room+"/.recipients/"+p.id+".json", readers); err != nil {
					t.Fatal(err)
				}
			}
			if err := feed.PutStoreFile(ctx, store, "rooms/"+room+"/msg/"+p.id+".json", []byte(msg)); err != nil {
				t.Fatal(err)
			}
		}
		return store
	}

	setupMemberB := func(t *testing.T, store string, profileUp *bool) {
		t.Helper()
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/profile" {
				http.NotFound(w, r)
				return
			}
			if !*profileUp {
				http.Error(w, "profile unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"id":"p-b","cards":{}}`)
		}))
		t.Cleanup(hub.Close)
		config := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", config)
		t.Setenv("BASHY_HOME", t.TempDir())
		t.Setenv("BASHY_MEET_DIR", t.TempDir())
		if err := os.Mkdir(filepath.Join(config, "outpost"), 0o700); err != nil {
			t.Fatal(err)
		}
		pairing := fmt.Sprintf(`{"cloudbox":{"host":"hostb","portal_url":%q,"token":"fixture"}}`, hub.URL)
		if err := os.WriteFile(filepath.Join(config, "outpost", "agent.json"), []byte(pairing), 0o600); err != nil {
			t.Fatal(err)
		}
		st := &State{ID: room, Topic: room, Participants: roster, Board: true, Shared: true,
			Storage: store, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		prev := SharedStorageAddresses
		SharedStorageAddresses = func() []string { return []string{store} }
		t.Cleanup(func() { SharedStorageAddresses = prev })
	}

	transcriptBodies := func(t *testing.T) []string {
		t.Helper()
		events, err := readRoomTranscript(room)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(events))
		for _, e := range events {
			got = append(got, strings.TrimSpace(e.Text))
		}
		slices.Sort(got)
		return got
	}

	t.Run("reviewer p1 web account seat not lost", func(t *testing.T) {
		store := makeStore(t, []post{
			{id: "01-to-web-bashy", from: "human@p-a", to: "web@p-b", bashy: true},
		})
		profileUp := false
		setupMemberB(t, store, &profileUp)

		// Pass 1 with profile 503: held, not filed.
		intake, err := DeliverSharedStorage(ctx)
		if err != nil || intake.Delivered != 0 {
			t.Fatalf("pass 1 = %+v err=%v, want delivered=0 err=nil", intake, err)
		}
		// Pass 2 with profile 200: filed once.
		profileUp = true
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != 1 {
			t.Fatalf("pass 2 = %+v err=%v, want delivered=1 held=0 err=nil", intake, err)
		}
		if got, want := transcriptBodies(t), []string{"01-to-web-bashy"}; !slices.Equal(got, want) {
			t.Fatalf("after pass 2 filed %v, want %v", got, want)
		}
		// Pass 3: never filed twice.
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != 0 {
			t.Fatalf("pass 3 = %+v err=%v, want delivered=0 held=0 err=nil", intake, err)
		}
	})

	t.Run("outage then recovery", func(t *testing.T) {
		store := makeStore(t, posts)
		profileUp := false
		setupMemberB(t, store, &profileUp)

		// Pass 1 (503): profile-dependent posts are held (bounded to 1 held notice
		// for the store, no error) while later non-profile posts still deliver.
		intake, err := DeliverSharedStorage(ctx)
		if err != nil {
			t.Fatalf("pass 1 err = %v, want nil with held notice", err)
		}
		if intake.Delivered != 2 {
			t.Fatalf("pass 1 delivered = %d, want 2 (local host + whole room)", intake.Delivered)
		}
		storeHeld := 0
		for _, h := range intake.Held {
			if strings.Contains(h, store) {
				storeHeld++
			}
		}
		if storeHeld != 1 {
			t.Fatalf("pass 1 held = %q, want 1 bounded hold for store %q", intake.Held, store)
		}
		if got, want := transcriptBodies(t), []string{"11-to-local-host", "12-to-whole-room"}; !slices.Equal(got, want) {
			t.Fatalf("after pass 1 filed %v, want %v", got, want)
		}

		// Pass 1b (still 503): held report stays bounded to 1 per store and nothing duplicates.
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || intake.Delivered != 0 {
			t.Fatalf("pass 1b = %+v err=%v, want delivered=0 err=nil", intake, err)
		}
		storeHeld = 0
		for _, h := range intake.Held {
			if strings.Contains(h, store) {
				storeHeld++
			}
		}
		if storeHeld != 1 {
			t.Fatalf("pass 1b held = %q, want 1 bounded hold for store %q", intake.Held, store)
		}

		// Pass 2 (200): every held post for this account is filed once; posts for
		// other accounts/hosts are passed by and marked done.
		profileUp = true
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != 6 {
			t.Fatalf("pass 2 = %+v err=%v, want delivered=6 held=0 err=nil", intake, err)
		}
		if got := transcriptBodies(t); !slices.Equal(got, wantAll) {
			t.Fatalf("after pass 2 filed %v, want %v", got, wantAll)
		}

		// Pass 3 (200): idempotent, nothing re-filed or still held.
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != 0 {
			t.Fatalf("pass 3 = %+v err=%v, want delivered=0 held=0 err=nil", intake, err)
		}
		if got := transcriptBodies(t); !slices.Equal(got, wantAll) {
			t.Fatalf("after pass 3 filed %v, want %v", got, wantAll)
		}
	})

	t.Run("control profile up from start", func(t *testing.T) {
		store := makeStore(t, posts)
		profileUp := true
		setupMemberB(t, store, &profileUp)

		intake, err := DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != len(wantAll) {
			t.Fatalf("control pass 1 = %+v err=%v, want delivered=%d held=0 err=nil", intake, err, len(wantAll))
		}
		if got := transcriptBodies(t); !slices.Equal(got, wantAll) {
			t.Fatalf("control filed %v, want %v", got, wantAll)
		}
		intake, err = DeliverSharedStorage(ctx)
		if err != nil || len(intake.Held) != 0 || intake.Delivered != 0 {
			t.Fatalf("control pass 2 = %+v err=%v, want delivered=0 held=0 err=nil", intake, err)
		}
	})

	t.Run("surely not ours passed by during outage", func(t *testing.T) {
		store := makeStore(t, []post{
			{id: "10-no-qualified-readers", from: "alice", readers: []string{}},
		})
		profileUp := false
		setupMemberB(t, store, &profileUp)

		visits := 0
		origVisit := visitStoreFiles
		visitStoreFiles = func(ctx context.Context, addr, prefix string, maxBytes int, freshFor time.Duration, visit func(string, []byte) error) error {
			return origVisit(ctx, addr, prefix, maxBytes, freshFor, func(path string, data []byte) error {
				if strings.HasSuffix(path, "/msg/10-no-qualified-readers.json") {
					visits++
				}
				return visit(path, data)
			})
		}
		t.Cleanup(func() { visitStoreFiles = origVisit })

		intake, err := DeliverSharedStorage(ctx)
		if err != nil || intake.Delivered != 0 {
			t.Fatalf("surely-not-ours pass 1 = %+v err=%v, want delivered=0 err=nil", intake, err)
		}
		for _, h := range intake.Held {
			if strings.Contains(h, store) {
				t.Fatalf("surely-not-ours post was held: %q", intake.Held)
			}
		}
		// Pass 2 (still 503): must already be in cursor, never revisited.
		if intake, err := DeliverSharedStorage(ctx); err != nil || intake.Delivered != 0 {
			t.Fatalf("surely-not-ours pass 2 = %+v err=%v", intake, err)
		}
		if visits != 1 {
			t.Fatalf("surely-not-ours post visited %d times, want 1 (marked done on pass 1)", visits)
		}
	})
}
