package contacts

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

type contactBook struct {
	Cards     map[string]social.View `json:"cards"`
	Members   map[string]string      `json:"members,omitempty"`
	Following map[string]bool        `json:"following,omitempty"`
}

type cache struct {
	path  string
	scope string
}

func newCache(base, credential string) (cache, error) {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return cache{}, err
		}
		home = filepath.Join(dir, ".bashy")
	}
	// The local cache can be read offline. Keep credentials and cards for
	// different viewers separate without storing the bearer token itself.
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(base+"\x00"+credential)))
	return cache{path: filepath.Join(home, "contacts.json"), scope: scope}, nil
}

func (c cache) read() (map[string]contactBook, error) {
	data, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]contactBook), nil
	}
	if err != nil {
		return nil, err
	}
	var books map[string]contactBook
	if err := json.Unmarshal(data, &books); err != nil {
		return nil, err
	}
	if books == nil {
		return nil, errors.New("contacts: invalid cache")
	}
	return books, nil
}

func (c cache) load() (contactBook, error) {
	books, err := c.read()
	return books[c.scope], err
}

func (c cache) update(change func(*contactBook) error) (contactBook, error) {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return contactBook{}, err
	}
	lock, err := lockfile.AcquireWithin(c.path+".lock", time.Second, lockfile.Holder{Name: "contacts"})
	if err != nil {
		return contactBook{}, fmt.Errorf("contacts: updating cache: %w", err)
	}
	defer lock.Release()

	books, err := c.read()
	if err != nil {
		return contactBook{}, err
	}
	book := books[c.scope]
	if book.Cards == nil {
		book.Cards = make(map[string]social.View)
	}
	if book.Following == nil {
		book.Following = make(map[string]bool)
	}
	if err := change(&book); err != nil {
		return contactBook{}, err
	}
	books[c.scope] = book

	tmp, err := os.CreateTemp(dir, ".contacts-*.json")
	if err != nil {
		return contactBook{}, err
	}
	defer os.Remove(tmp.Name())
	writeErr := json.NewEncoder(tmp).Encode(books)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return contactBook{}, err
	}
	return book, os.Rename(tmp.Name(), c.path)
}

func (b contactBook) views() []social.View {
	views := make([]social.View, 0, len(b.Cards))
	for _, view := range b.Cards {
		views = append(views, view)
	}
	sort.Slice(views, func(i, j int) bool {
		return views[i].ID < views[j].ID
	})
	return views
}

func (b contactBook) find(name string) (social.View, error) {
	if view, ok := b.Cards[name]; ok {
		return view, nil
	}
	var match social.View
	for _, view := range b.Cards {
		if strings.EqualFold(view.Card.DisplayName, name) {
			if match.ID != "" {
				return social.View{}, fmt.Errorf("contacts: more than one contact named %q; use its profile ID", name)
			}
			match = view
		}
	}
	if match.ID == "" {
		return social.View{}, fmt.Errorf("contacts: %q is not in the contact book", name)
	}
	return match, nil
}

func connection(master, token string) (cache, *boundary.Client, *social.Client, error) {
	member, memberErr := fleet.NewMemberClient(master, token)
	if memberErr == nil {
		cache, err := newCache(member.BaseURL, member.Token)
		return cache, member, &social.Client{BaseURL: member.BaseURL, HTTP: member.HTTP}, err
	}
	base, _ := fleet.ResolveMaster(master, token)
	cache, err := newCache(base, "")
	return cache, nil, &social.Client{BaseURL: base}, err
}

func load(master, token string) (contactBook, error) {
	cache, _, _, err := connection(master, token)
	if err != nil {
		return contactBook{}, err
	}
	return cache.load()
}

func find(master, token, name string) (social.View, error) {
	book, err := load(master, token)
	if err != nil {
		return social.View{}, err
	}
	return book.find(name)
}

// List returns the current viewer's cached cards without refreshing them.
func List(master, token string) ([]social.View, error) {
	book, err := load(master, token)
	if err != nil {
		return nil, err
	}
	return book.views(), nil
}

// ChatAddress resolves a cached member by display name or profile ID. The
// routing email comes from membership, independently of the card's reach fields.
func ChatAddress(name string) (string, error) {
	name = strings.TrimSpace(name)
	if local, domain, ok := strings.Cut(name, "@"); ok && local != "" && domain != "" &&
		!strings.Contains(domain, "@") && !strings.ContainsAny(name, " \t\r\n") {
		return strings.ToLower(name), nil
	}
	book, err := load("", "")
	if err != nil {
		return "", err
	}
	view, err := book.find(name)
	if err != nil {
		return "", err
	}
	if address := book.Members[view.ID]; address != "" {
		return address, nil
	}
	return "", fmt.Errorf("contacts: no cached membership address for %q; run contacts sync or use the account email", name)
}
