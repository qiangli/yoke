package contacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

var profileIDPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

func validProfileID(id string) bool {
	return id != "." && id != ".." && profileIDPattern.MatchString(id)
}

func profileID(input string) (string, error) {
	if validProfileID(input) {
		return input, nil
	}
	page, err := url.Parse(input)
	if err == nil && page.Scheme == "https" && page.Hostname() != "" && page.User == nil && !page.ForceQuery && page.RawQuery == "" {
		id := strings.TrimPrefix(strings.TrimSuffix(page.Path, "/"), "/")
		if validProfileID(id) {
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

func memberEmails(ctx context.Context, client *boundary.Client) ([]string, map[string]string, error) {
	members, stale, err := client.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	if stale {
		return nil, nil, errors.New("contacts: membership list is offline")
	}
	raw, err := client.Do(ctx, http.MethodGet, "/api/v1/members/of", nil)
	if err != nil {
		return nil, nil, err
	}
	var env struct {
		Of []boundary.MemberOf `json:"of"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, err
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
	for _, row := range env.Of {
		appendActive(row.OwnerEmail, row.Status)
	}
	slices.Sort(emails)
	return slices.Compact(emails), circles, nil
}

func refresh(ctx context.Context, book *book.Book, member *boundary.Client, public *social.Client) error {
	fresh := make(map[string]social.View)
	addresses := make(map[string]string)
	circles := make(map[string]string)
	if member != nil {
		if err := refreshMembers(ctx, member, fresh, addresses, circles); err != nil {
			return err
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
	return nil
}

func refreshMembers(ctx context.Context, member *boundary.Client, fresh map[string]social.View, addresses, circles map[string]string) error {
	client := &social.Client{BaseURL: member.BaseURL, Token: member.Token, HTTP: member.HTTP}
	emails, localCircles, err := memberEmails(ctx, member)
	if err != nil {
		return err
	}
	for _, email := range emails {
		view, err := client.GetProfileByEmail(ctx, email)
		if social.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !validProfileID(view.ID) {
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
