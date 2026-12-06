package cloudboxfake

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/qiangli/yoke/pkg/social/card"
)

const chatFixture = "/api/v1/chat/circles/team"

func chatAccounts(t *testing.T) (*Fake, call, string, string, string) {
	t.Helper()
	f := New(t)
	f.EnableChatBuffer()
	c := call{t, f.URL()}
	owner := f.AddOwner("owner@fixture.invalid")
	member := f.AddOwner("member@fixture.invalid")
	inv := c.want(201, "POST", "/api/v1/members", owner, map[string]string{"email": "member@fixture.invalid", "circle": "team"})
	c.want(200, "POST", "/api/v1/member/invitations/"+str(obj(inv, "invitation"), "id")+"/accept", member, map[string]string{"circle": "team"})
	f.SeedProfile("member@fixture.invalid", card.Profile{ID: "member-profile"})
	return f, c, owner, f.PairHost(t, owner, "sender"), f.PairHost(t, member, "receiver")
}

func chatMessage(id string) map[string]any {
	return map[string]any{"id": id, "room": "room", "from": "agent@sender", "to": []string{"agent@receiver"}, "body": "hello"}
}

func TestChatBufferPostReadAckExpiry(t *testing.T) {
	f, c, _, sender, receiver := chatAccounts(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.SetNow(func() time.Time { return now })

	c.want(403, "POST", chatFixture+"/posts", receiver, chatMessage("post"))
	c.want(403, "GET", chatFixture+"/posts?seat=agent@receiver", sender, nil)
	outsider := f.PairHost(t, f.AddOwner("outsider@fixture.invalid"), "outsider")
	c.want(403, "GET", chatFixture+"/posts?seat=agent@outsider", outsider, nil)

	post := chatMessage("post")
	post["body"] = strings.Repeat("x", 8192)
	err := c.want(413, "POST", chatFixture+"/posts", sender, post)
	if str(err, "fix") == "" {
		t.Fatalf("missing repair in error %v", err)
	}
	post["body"] = "hello"
	first := c.want(201, "POST", chatFixture+"/posts", sender, post)
	post["body"] = "different"
	repeat := c.want(201, "POST", chatFixture+"/posts", sender, post)
	if first["id"] != "post" || first["expires_at"] != now.Add(7*24*time.Hour).Format(time.RFC3339) || first["expires_at"] != repeat["expires_at"] {
		t.Fatalf("post and retry = %v, %v", first, repeat)
	}
	c.want(201, "POST", chatFixture+"/posts", sender, map[string]any{"id": "private", "room": "room", "from": "agent@sender", "to": []string{"another@receiver"}})
	read := chatFixture + "/posts?seat=agent@receiver"
	page := c.want(200, "GET", read, receiver, nil)
	if posts := list(page, "posts"); len(posts) != 1 || posts[0].(map[string]any)["body"] != "hello" || posts[0].(map[string]any)["stored"] != false {
		t.Fatalf("read page = %v", page)
	}
	if cursor := str(page, "cursor"); cursor == "" || len(list(c.want(200, "GET", read+"&after="+url.QueryEscape(cursor), receiver, nil), "posts")) != 0 {
		t.Fatalf("cursor did not advance: %v", page)
	}
	ack := chatFixture + "/posts/post/ack"
	c.want(403, "POST", ack, receiver, map[string]string{"seat": "another@receiver"})
	for i := 0; i < 2; i++ {
		c.want(204, "POST", ack, receiver, map[string]string{"seat": "agent@receiver"})
	}
	if len(list(c.want(200, "GET", read, receiver, nil), "posts")) != 1 {
		t.Fatal("fully acknowledged post disappeared before storage")
	}
	expired := now.Add(7 * 24 * time.Hour)
	f.SetNow(func() time.Time { return expired })
	if len(list(c.want(200, "GET", read, receiver, nil), "posts")) != 0 {
		t.Fatal("post survived expiry")
	}
}

func TestChatBufferWait(t *testing.T) {
	f, c, _, sender, receiver := chatAccounts(t)
	wait := chatFixture + "/wait?seat=agent@receiver&timeout=1"
	request := httptest.NewRequest("GET", wait, nil)
	request.Header.Set("Authorization", "Bearer "+receiver)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Master.Config.Handler.ServeHTTP(response, request)
	}()
	select {
	case <-done:
		t.Fatalf("wait returned before post: %s", response.Body)
	case <-time.After(50 * time.Millisecond):
	}
	c.want(201, "POST", chatFixture+"/posts", sender, chatMessage("wake"))
	var page map[string]any
	select {
	case <-done:
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || response.Code != 200 || len(list(page, "posts")) != 1 {
			t.Fatalf("wait status = %d, page = %s", response.Code, response.Body)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("post did not wake long poll")
	}
	start := time.Now()
	empty := c.want(200, "GET", wait+"&after="+url.QueryEscape(str(page, "cursor")), receiver, nil)
	if time.Since(start) < 900*time.Millisecond || len(list(empty, "posts")) != 0 || empty["cursor"] != page["cursor"] {
		t.Fatalf("timed out wait = %v after %v", empty, time.Since(start))
	}
}

func chatBareRepo(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "circle repo.git")
	_, err := gogit.PlainInit(path, true)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func chatHeadFile(t *testing.T, repoPath, path string) (string, string) {
	t.Helper()
	repo, err := gogit.PlainOpen(repoPath)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	file, err := commit.File(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := file.Contents()
	if err != nil {
		t.Fatal(err)
	}
	return head.Hash().String(), data
}

func TestChatStoreLinkVerifyDelete(t *testing.T) {
	_, c, owner, _, member := chatAccounts(t)
	path := chatBareRepo(t)
	store := chatFixture + "/store"
	body := map[string]string{"kind": "git", "address": (&url.URL{Scheme: "file", Path: path}).String()}
	c.want(403, "POST", store, member, body)
	c.want(403, "DELETE", store, member, nil)
	c.want(403, "POST", store+"/verify", member, nil)
	c.want(404, "POST", store+"/verify", owner, nil)
	link := c.want(200, "POST", store, owner, body)
	if !strings.HasPrefix(str(link, "public_key"), "ssh-ed25519 ") || link["title"] != "bashy circle team" {
		t.Fatalf("store link = %v", link)
	}
	c.want(200, "POST", store+"/verify", owner, nil)
	if result := c.want(200, "GET", store, owner, nil); result["verified"] != true || result["address"] != body["address"] {
		t.Fatalf("verified store = %v", result)
	}
	c.want(204, "DELETE", store, owner, nil)
	c.want(404, "POST", store+"/verify", owner, nil)

	nonBare := filepath.Join(t.TempDir(), "worktree")
	if _, err := gogit.PlainInit(nonBare, false); err != nil {
		t.Fatal(err)
	}
	body["address"] = nonBare
	c.want(200, "POST", store, owner, body)
	c.want(422, "POST", store+"/verify", owner, nil)
}

func TestChatForwarderWritesOnce(t *testing.T) {
	_, c, owner, sender, receiver := chatAccounts(t)
	path := chatBareRepo(t)
	c.want(200, "POST", chatFixture+"/store", owner, map[string]string{"kind": "git", "address": path})
	posts := chatFixture + "/posts"
	envelope := []byte(`{"id": "post", "room_id": "room", "custom": [ 1 ]}`)
	raw := json.RawMessage(`{"id":"post","room":"room","from":"agent@sender","to":["agent@receiver","another@receiver"],"envelope":` + string(envelope) + `}`)
	c.want(201, "POST", posts, sender, raw)
	head, data := chatHeadFile(t, path, "rooms/room/msg/post.json")
	if data != string(envelope) {
		t.Fatalf("stored envelope = %q, want %q", data, envelope)
	}
	read := posts + "?seat=agent@receiver"
	page := c.want(200, "GET", read, receiver, nil)
	if got := list(page, "posts"); len(got) != 1 || got[0].(map[string]any)["stored"] != true {
		t.Fatalf("stored post = %v", page)
	}
	c.want(204, "POST", posts+"/post/ack", receiver, map[string]string{"seat": "agent@receiver"})
	if len(list(c.want(200, "GET", read, receiver, nil), "posts")) != 1 {
		t.Fatal("post removed before every recipient acknowledged it")
	}
	c.want(204, "POST", posts+"/post/ack", receiver, map[string]string{"seat": "another@receiver"})
	if len(list(c.want(200, "GET", read, receiver, nil), "posts")) != 0 {
		t.Fatal("stored post remained after every recipient acknowledged it")
	}
	c.want(201, "POST", posts, sender, chatMessage("post"))
	if after, _ := chatHeadFile(t, path, "rooms/room/msg/post.json"); after != head {
		t.Fatal("retry made a second commit")
	}
	// A fresh fake has no buffer receipt and must still skip the existing file.
	_, c2, owner2, sender2, receiver2 := chatAccounts(t)
	c2.want(200, "POST", chatFixture+"/store", owner2, map[string]string{"kind": "git", "address": (&url.URL{Scheme: "file", Path: path}).String()})
	c2.want(201, "POST", posts, sender2, chatMessage("post"))
	if after, got := chatHeadFile(t, path, "rooms/room/msg/post.json"); after != head || got != data {
		t.Fatal("forwarder overwrote a preexisting post")
	}
	if got := list(c2.want(200, "GET", read, receiver2, nil), "posts"); len(got) != 1 || got[0].(map[string]any)["stored"] != true {
		t.Fatalf("preexisting file was not marked stored: %v", got)
	}
	c2.want(201, "POST", posts, sender2, chatMessage("minimal"))
	_, data = chatHeadFile(t, path, "rooms/room/msg/minimal.json")
	var minimal map[string]any
	if err := json.Unmarshal([]byte(data), &minimal); err != nil || len(minimal) != 7 ||
		minimal["room_id"] != "room" || minimal["id"] != "minimal" || minimal["kind"] != "message" ||
		minimal["from"] != "agent@sender" || minimal["to"] != "agent@receiver" || minimal["body"] != "hello" || str(minimal, "at") == "" {
		t.Fatalf("minimal envelope = %s, error = %v", data, err)
	}
}

func TestChatRoomsAndHistory(t *testing.T) {
	f, c, _, sender, receiver := chatAccounts(t)
	path := chatBareRepo(t)
	f.SeedProfile("owner@fixture.invalid", card.Profile{ID: "owner-profile", Cards: map[string]card.Card{
		"team": {Links: []string{path + "#bashy-circle-storage=team"}},
	}})
	for i, id := range []string{"first", "last"} {
		post := chatMessage(id)
		at := time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)
		post["envelope"] = map[string]any{"id": id, "room_id": "room", "topic": "Discussion", "roster": []string{"agent@sender", "product@member-profile"}, "at": at}
		c.want(201, "POST", chatFixture+"/posts", sender, post)
	}
	member := f.AddOwnerSession("member@fixture.invalid")
	rooms := chatFixture + "/rooms?seat=product@member-profile"
	c.want(403, "GET", rooms, receiver, nil)
	index := list(c.want(200, "GET", rooms, member, nil), "rooms")
	if len(index) != 1 || index[0].(map[string]any)["room"] != "room" ||
		index[0].(map[string]any)["topic"] != "Discussion" || index[0].(map[string]any)["updated_at"] != "2026-01-01T00:01:00Z" ||
		len(list(index[0].(map[string]any), "roster")) != 2 {
		t.Fatalf("rooms = %v", index)
	}
	history := chatFixture + "/rooms/room/history?seat=product@member-profile&limit=1"
	c.want(403, "GET", history, receiver, nil)
	human := "human@member-profile"
	if rooms := list(c.want(200, "GET", chatFixture+"/rooms?seat="+human, member, nil), "rooms"); len(rooms) != 1 {
		t.Fatalf("human seat saw %d rooms in its circle", len(rooms))
	}
	if posts := list(c.want(200, "GET", chatFixture+"/rooms/room/history?seat="+human, member, nil), "posts"); len(posts) != 0 {
		t.Fatalf("human seat saw posts addressed to another seat: %v", posts)
	}
	for i, id := range []string{"last", "first"} {
		page := c.want(200, "GET", history, member, nil)
		entries := list(page, "posts")
		if len(entries) != 1 || entries[0].(map[string]any)["id"] != id || (i == 0 && page["next"] != id) || (i == 1 && page["next"] != "") {
			t.Fatalf("history = %v, want %s", page, id)
		}
		history += "&before=" + str(page, "next")
	}
}

// Off by default: a fake hub without EnableChatBuffer answers the buffer
// routes 404, like a hub released before the buffer.
func TestChatBufferOffByDefault(t *testing.T) {
	f := New(t)
	owner := f.AddOwner("owner@fixture.invalid")
	req, err := http.NewRequest("GET", f.URL()+chatFixture+"/posts?seat=x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+owner)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("buffer route without EnableChatBuffer = %d, want 404", resp.StatusCode)
	}
}
