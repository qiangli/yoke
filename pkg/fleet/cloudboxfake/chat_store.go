package cloudboxfake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-billy/v5/memfs"
	"github.com/go-git/go-billy/v5/util"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"
	_ "github.com/qiangli/yoke/git" // Install the in-process local Git transport.
)

type chatStoreLink struct {
	Kind      string `json:"kind"`
	Address   string `json:"address"`
	PublicKey string `json:"public_key,omitempty"`
	Title     string `json:"title,omitempty"`
	Verified  bool   `json:"verified"`
}

func (f *Fake) chatStoreAddress(key chatCircleKey) string {
	if circle := f.chatCircles[key]; circle != nil && circle.link != nil {
		return circle.link.Address
	}
	// Local sandbox stores can be set with profile storage set, which
	// publishes a tagged card link without provisioning a deploy key.
	if p := f.profiles[key.owner]; p != nil {
		for _, link := range p.Cards[key.name].Links {
			if address, name, ok := strings.Cut(link, "#bashy-circle-storage="); ok && name == key.name {
				return address
			}
		}
	}
	return ""
}

func (f *Fake) serveChatStore(w http.ResponseWriter, r *http.Request, key chatCircleKey, route string, link chatStoreLink) *apiError {
	// The hub reserves the owner and public audiences: they are not circles,
	// so its store routes refuse them (api.ValidCircle). Mirror that here so a
	// client that links them fails in tests the way it fails live.
	if key.name == "owner" || key.name == "public" {
		return chatError(400, "invalid_circle", "The URL does not contain a valid circle slug.", "Use the circle slug under the authenticated owner's account.")
	}
	circle := f.chatCircleState(key)
	switch {
	case r.Method == http.MethodPost && route == "store":
		if link.Kind != "git" || strings.TrimSpace(link.Address) == "" {
			return chatError(400, "invalid_store", "a git store needs a repository address", "retry POST /store with kind git and a repository address")
		}
		link.PublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		link.Title = "bashy circle " + key.name
		link.Verified = false
		circle.link = &link
		writeJSON(w, http.StatusOK, link)
	case r.Method == http.MethodGet && route == "store":
		if circle.link == nil || circle.link.Address == "" {
			return chatStoreMissing()
		}
		writeJSON(w, http.StatusOK, circle.link)
	case r.Method == http.MethodDelete && route == "store":
		circle.link = &chatStoreLink{}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && route == "store/verify":
		address := f.chatStoreAddress(key)
		if address == "" {
			return chatStoreMissing()
		}
		if _, _, err := openChatRepo(address); err != nil {
			return chatError(422, "unverifiable_store", "the store is not an accessible local bare Git repository", "create the repository with git init --bare REPO and retry POST /store with its path, then POST /store/verify")
		}
		if circle.link != nil {
			circle.link.Verified = true
		}
		writeJSON(w, http.StatusOK, map[string]bool{"verified": true})
	default:
		return noChatRoute()
	}
	return nil
}

func chatStoreMissing() *apiError {
	return chatError(404, "store_not_linked", "the circle has no linked store", "link a local bare Git repository with POST /store")
}

// openChatRepo refuses network transports and non-bare repositories. Normalize
// file URLs to paths before handing them to the in-process Git transport.
func openChatRepo(address string) (*gogit.Repository, string, error) {
	if strings.HasPrefix(address, "file:") {
		u, err := url.Parse(address)
		if err != nil || (u.Host != "" && u.Host != "localhost") || u.User != nil ||
			u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" || u.Path == "" {
			return nil, "", gogit.ErrRepositoryNotExists
		}
		address = filepath.FromSlash(u.Path)
	}
	if address == "" || strings.Contains(address, "://") {
		return nil, "", gogit.ErrRepositoryNotExists
	}
	path, err := filepath.Abs(address)
	if err != nil {
		return nil, "", err
	}
	repo, err := gogit.PlainOpen(path)
	if err != nil {
		return nil, "", err
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, "", err
	}
	if !cfg.Core.IsBare {
		return nil, "", gogit.ErrRepositoryNotExists
	}
	return repo, path, nil
}

func forwardChatPost(ctx context.Context, address string, p *chatPost) bool {
	repo, path, err := openChatRepo(address)
	if err != nil {
		return false
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil || head.Type() != plumbing.SymbolicReference || !head.Target().IsBranch() {
		return false
	}
	branch := head.Target()
	name := "rooms/" + p.Room + "/msg/" + p.ID + ".json"
	data := []byte(p.Envelope)
	if len(data) == 0 {
		to := "" // The room-store envelope uses an empty to for a room post.
		if len(p.To) == 1 {
			to = p.To[0]
		}
		data, err = json.Marshal(chatEnvelope{ID: p.ID, Room: p.Room, From: p.From, To: to, Kind: "message", Body: p.Body, At: p.At})
		if err != nil {
			return false
		}
	}
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		stored, retry := pushChatFile(ctx, path, branch, name, data, p.At)
		if !retry {
			return stored
		}
	}
	return false
}

func pushChatFile(ctx context.Context, remote string, branch plumbing.ReferenceName, name string, data []byte, at time.Time) (stored, retry bool) {
	fs := memfs.New()
	storage := memory.NewStorage()
	clone, err := gogit.CloneContext(ctx, storage, fs, &gogit.CloneOptions{
		URL: remote, ReferenceName: branch, SingleBranch: true, Tags: gogit.NoTags,
	})
	if errors.Is(err, plumbing.ErrReferenceNotFound) || errors.Is(err, transport.ErrEmptyRemoteRepository) {
		clone, err = gogit.InitWithOptions(memory.NewStorage(), fs, gogit.InitOptions{DefaultBranch: branch})
		if err != nil {
			return false, false
		}
		_, err = clone.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remote}})
	}
	if err != nil {
		return false, false
	}
	// A committed path is immutable, including a path written directly by
	// an outpost. Refuse to follow symlinks in the checkout.
	for _, dir := range []string{"rooms", filepath.Dir(filepath.Dir(name)), filepath.Dir(name)} {
		if info, err := fs.Lstat(dir); err == nil && !info.IsDir() {
			return false, false
		}
	}
	if _, err := fs.Lstat(name); err == nil {
		return true, false
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	if err := fs.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return false, false
	}
	if err := util.WriteFile(fs, name, data, 0o644); err != nil {
		return false, false
	}
	wt, err := clone.Worktree()
	if err != nil {
		return false, false
	}
	if _, err := wt.Add(name); err != nil {
		return false, false
	}
	if _, err := wt.Commit("chat: store "+name, &gogit.CommitOptions{
		Author: &object.Signature{Name: "Fake chat hub", Email: "chat@fixture.invalid", When: at},
	}); err != nil {
		return false, false
	}
	err = clone.PushContext(ctx, &gogit.PushOptions{
		RefSpecs: []config.RefSpec{config.RefSpec(branch.String() + ":" + branch.String())},
	})
	stored = err == nil || errors.Is(err, gogit.NoErrAlreadyUpToDate)
	return stored, !stored
}

type chatEnvelope struct {
	ID     string    `json:"id"`
	Room   string    `json:"room_id"`
	Topic  string    `json:"topic,omitempty"`
	Roster []string  `json:"roster,omitempty"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Kind   string    `json:"kind"`
	Body   string    `json:"body"`
	At     time.Time `json:"at"`
}

type chatHistoryPost struct {
	chatEnvelope
	raw json.RawMessage
}

type chatRoom struct {
	Room      string    `json:"room"`
	Topic     string    `json:"topic"`
	Roster    []string  `json:"roster"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (f *Fake) serveChatRooms(w http.ResponseWriter, r *http.Request, key chatCircleKey, seat, route string) *apiError {
	var room string
	if route != "rooms" {
		var ok bool
		room, ok = strings.CutSuffix(strings.TrimPrefix(route, "rooms/"), "/history")
		if !ok || !chatPathID(room) {
			return noChatRoute()
		}
	}
	posts, err := readChatStore(f.chatStoreAddress(key), room, seat)
	if err != nil {
		return chatError(422, "unreadable_store", "the local bare Git store could not be read", "check the repository with git --git-dir=REPO fsck and retry the chat API call")
	}
	if room == "" {
		rooms := []chatRoom{}
		indices := make(map[string]int)
		for _, p := range posts {
			if i, ok := indices[p.Room]; ok {
				if rooms[i].Topic == "" {
					rooms[i].Topic = p.Topic
				}
				if len(rooms[i].Roster) == 0 && len(p.Roster) != 0 {
					rooms[i].Roster = p.Roster
				}
				continue
			}
			indices[p.Room] = len(rooms)
			rooms = append(rooms, chatRoom{p.Room, p.Topic, append([]string{}, p.Roster...), p.At})
		}
		writeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
		return nil
	}
	q := r.URL.Query()
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 {
			return chatError(400, "invalid_limit", "limit must be a positive number of posts", "retry GET /rooms/{room}/history?seat=SEAT&limit=50")
		}
	}
	if before := q.Get("before"); before != "" {
		i := slices.IndexFunc(posts, func(p chatHistoryPost) bool { return p.ID == before })
		if i < 0 {
			return chatError(400, "invalid_before", "before does not identify a visible post in the room", "retry GET /rooms/{room}/history with the next id from the previous page")
		}
		posts = posts[i+1:]
	}
	next := ""
	if len(posts) > limit {
		next = posts[limit-1].ID
		posts = posts[:limit]
	}
	result := make([]json.RawMessage, 0, len(posts))
	for _, p := range posts {
		result = append(result, p.raw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"posts": result, "next": next})
	return nil
}

func readChatStore(address, room, seat string) ([]chatHistoryPost, error) {
	if address == "" {
		return nil, nil
	}
	repo, _, err := openChatRepo(address)
	if err != nil {
		return nil, err
	}
	head, err := repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil // The default branch is still unborn.
	}
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	var posts []chatHistoryPost
	err = tree.Files().ForEach(func(file *object.File) error {
		parts := strings.Split(file.Name, "/")
		if len(parts) != 4 || parts[0] != "rooms" || parts[2] != "msg" ||
			(room != "" && parts[1] != room) || !strings.HasSuffix(parts[3], ".json") {
			return nil
		}
		reader, err := file.Reader()
		if err != nil {
			return err
		}
		defer reader.Close()
		raw, err := io.ReadAll(io.LimitReader(reader, chatPostMax+1))
		if err != nil {
			return err
		}
		var p chatHistoryPost
		if len(raw) > chatPostMax || json.Unmarshal(raw, &p.chatEnvelope) != nil ||
			p.Room != parts[1] || p.ID+".json" != parts[3] {
			return nil
		}
		if room != "" && !p.addressedTo(seat) {
			return nil
		}
		p.raw = raw
		posts = append(posts, p)
		return nil
	})
	slices.SortFunc(posts, func(a, b chatHistoryPost) int {
		if order := b.At.Compare(a.At); order != 0 {
			return order
		}
		return cmp.Compare(b.ID, a.ID)
	})
	return posts, err
}

func (p chatEnvelope) addressedTo(seat string) bool {
	if p.To == seat {
		return true
	}
	to := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p.To), "@"))
	return (to == "" || strings.EqualFold(to, "all")) && slices.Contains(p.Roster, seat)
}
