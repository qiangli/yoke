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
