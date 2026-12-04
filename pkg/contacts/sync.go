package contacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/boundary"
	contactbook "github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

func profileID(input string) (string, error) {
	if contactbook.ValidProfileID(input) {
		return input, nil
	}
	page, err := url.Parse(input)
	if err == nil && page.Scheme == "https" && page.Hostname() != "" && page.User == nil && !page.ForceQuery && page.RawQuery == "" {
		id := strings.TrimPrefix(strings.TrimSuffix(page.Path, "/"), "/")
		if contactbook.ValidProfileID(id) {
			return id, nil
		}
	}
	return "", errors.New("contacts: expected a profile ID or HTTPS profile page URL")
}

func getProfile(ctx context.Context, client *social.Client, id string) (social.View, error) {
	view, err := client.GetProfile(ctx, id)
	if err == nil && view.ID != id {
		return social.View{}, errors.New("contacts: unexpected profile ID in response")
	}
	return view, err
}

func memberEmails(ctx context.Context, client *boundary.Client) ([]string, map[string]string, map[string]bool, error) {
	members, stale, err := client.List(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if stale {
		return nil, nil, nil, errors.New("contacts: membership list is offline")
	}
	raw, err := client.Do(ctx, http.MethodGet, "/api/v1/members/of", nil)
	if err != nil {
		return nil, nil, nil, err
	}
	var env struct {
		Of []boundary.MemberOf `json:"of"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, nil, err
	}

	var emails []string
	circles := make(map[string]string)
	appendActive := func(email, status string) {
		if email = strings.ToLower(strings.TrimSpace(email)); status == "active" && email != "" {
			emails = append(emails, email)
		}
	}
	for _, row := range members {
		appendActive(row.Email, row.Status)
		if row.Status == "active" && row.Circle != "" {
			circles[strings.ToLower(strings.TrimSpace(row.Email))] = row.Circle
		}
	}
	owners := make(map[string]bool)
	for _, row := range env.Of {
		appendActive(row.OwnerEmail, row.Status)
		if email := strings.ToLower(strings.TrimSpace(row.OwnerEmail)); row.Status == "active" && email != "" {
			owners[email] = true
		}
	}
	slices.Sort(emails)
	return slices.Compact(emails), circles, owners, nil
}

func refresh(ctx context.Context, book *contactbook.Book, member *boundary.Client, public *social.Client) error {
	fresh := make(map[string]social.View)
	addresses := make(map[string]string)
	circles := make(map[string]string)
	circleOwners := make(map[string]bool)
	former := book.FormerMembers
	if member != nil {
		emails, localCircles, owners, err := memberEmails(ctx, member)
		if err != nil {
			return err
		}
		if err := refreshMembers(ctx, member, emails, localCircles, fresh, addresses, circles); err != nil {
			return err
		}
		for id, email := range addresses {
			if owners[email] {
				circleOwners[id] = true
			}
		}
		former = maps.Clone(former)
		if former == nil {
			former = make(map[string]contactbook.FormerMember)
		}
		for id, email := range book.Members {
			if !slices.Contains(emails, email) {
				former[id] = contactbook.FormerMember{Email: email, Name: book.Cards[id].Card.DisplayName}
			}
		}
		for id, previous := range former {
			if slices.Contains(emails, previous.Email) {
				delete(former, id)
			}
		}
	}
	for id := range book.Following {
		if _, exists := fresh[id]; exists {
			continue
		}
		view, err := getProfile(ctx, public, id)
		if social.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		fresh[id] = view
	}
	book.Cards = fresh
	book.Members = addresses
	book.Circles = circles
	book.CircleOwners = circleOwners
	book.FormerMembers = former
	return nil
}

func refreshMembers(ctx context.Context, member *boundary.Client, emails []string, localCircles map[string]string, fresh map[string]social.View, addresses, circles map[string]string) error {
	client := &social.Client{BaseURL: member.BaseURL, Token: member.Token, HTTP: member.HTTP}
	for _, email := range emails {
		view, err := client.GetProfileByEmail(ctx, email)
		if social.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !contactbook.ValidProfileID(view.ID) {
			return fmt.Errorf("contacts: invalid profile ID in response")
		}
		fresh[view.ID] = view
		addresses[view.ID] = email
		if circle := localCircles[email]; circle != "" {
			circles[view.ID] = circle
		}
	}
	return nil
}
