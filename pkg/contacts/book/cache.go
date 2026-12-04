// Package book stores local contact cards and owner policy shared by contact transports.
package book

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

type Book struct {
	Cards         map[string]social.View  `json:"cards"`
	Members       map[string]string       `json:"members,omitempty"`
	CircleOwners  map[string]bool         `json:"circle_owners,omitempty"`
	Circles       map[string]string       `json:"circles,omitempty"`
	Following     map[string]bool         `json:"following,omitempty"`
	FormerMembers map[string]FormerMember `json:"former_members,omitempty"`
}

type Cache struct {
	path  string
	scope string
}

func NewCache(base, credential string) (Cache, error) {
	home, err := stateDir()
	if err != nil {
		return Cache{}, err
	}
	// The local cache can be read offline. Keep credentials and cards for
	// different viewers separate without storing the bearer token itself.
	scope := fmt.Sprintf("%x", sha256.Sum256([]byte(base+"\x00"+credential)))
	return Cache{path: filepath.Join(home, "contacts.json"), scope: scope}, nil
}

func (c Cache) read() (map[string]Book, error) {
	data, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]Book), nil
	}
	if err != nil {
		return nil, err
	}
	var books map[string]Book
	if err := json.Unmarshal(data, &books); err != nil {
		return nil, err
	}
	if books == nil {
		return nil, errors.New("contacts: invalid cache")
	}
	return books, nil
}

func (c Cache) Load() (Book, error) {
	books, err := c.read()
	return books[c.scope], err
}

func (c Cache) Update(change func(*Book) error) (Book, error) {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Book{}, err
	}
	lock, err := lockfile.AcquireWithin(c.path+".lock", time.Second, lockfile.Holder{Name: "contacts"})
	if err != nil {
		return Book{}, fmt.Errorf("contacts: updating cache: %w", err)
	}
	defer lock.Release()

	books, err := c.read()
	if err != nil {
		return Book{}, err
	}
	book := books[c.scope]
	if book.Cards == nil {
		book.Cards = make(map[string]social.View)
	}
	if book.Following == nil {
		book.Following = make(map[string]bool)
	}
	if err := change(&book); err != nil {
		return Book{}, err
	}
	books[c.scope] = book

	return book, writeJSON(c.path, books)
}

func writeJSON(path string, value any) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".contacts-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	writeErr := json.NewEncoder(tmp).Encode(value)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (b Book) Views() []social.View {
	views := make([]social.View, 0, len(b.Cards))
	for _, view := range b.Cards {
		views = append(views, view)
	}
	sort.Slice(views, func(i, j int) bool {
		return views[i].ID < views[j].ID
	})
	return views
}

func (b Book) Find(name string) (social.View, error) {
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

func Connection(master, token string) (Cache, *boundary.Client, *social.Client, error) {
	base, credential, _ := fleet.ResolveSocialAccount(master, token)
	store, err := NewCache(base, credential)
	public := &social.Client{BaseURL: base}
	if credential == "" {
		return store, nil, public, err
	}
	return store, &boundary.Client{BaseURL: base, Token: credential, HTTP: social.AccountHTTPClient()}, public, err
}

func Load(master, token string) (Book, error) {
	store, _, _, err := Connection(master, token)
	if err != nil {
		return Book{}, err
	}
	return store.Load()
}
