package contacts

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

func find(master, token, name string) (social.View, error) {
	cached, err := book.Load(master, token)
	if err != nil {
		return social.View{}, err
	}
	return cached.Find(name)
}

// List returns the current viewer's cached cards without refreshing them.
func List(master, token string) ([]social.View, error) {
	cached, err := book.Load(master, token)
	if err != nil {
		return nil, err
	}
	return cached.Views(), nil
}

// ChatAddress resolves a cached member by name or ID, or accepts an account email.
func ChatAddress(name string) (string, error) {
	name = strings.TrimSpace(name)
	if email := book.Email(name); email != "" {
		return email, nil
	}
	cached, err := book.Load("", "")
	if err != nil {
		return "", err
	}
	view, err := cached.Find(name)
	if err != nil {
		return "", err
	}
	if address := cached.Members[view.ID]; address != "" {
		return address, nil
	}
	return "", fmt.Errorf("contacts: no cached membership address for %q; run contacts sync or use the account email", name)
}

// AuthorizeChat checks the owner policy before dispatching to the local outpost.
func AuthorizeChat(ctx context.Context, address, role string) error {
	agent := book.Agent(ctx)
	if agent == "" {
		return nil
	}
	target := book.Target{Email: address}
	cached, err := book.Load("", "")
	if err != nil {
		return err
	}
	for id, email := range cached.Members {
		if strings.EqualFold(email, address) {
			target = cached.Target(id)
			break
		}
	}
	return book.Authorize(agent, book.Chat, target, "sphere:"+role)
}
