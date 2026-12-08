package social

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/qiangli/yoke/pkg/social/card"
)

// ValidGroupName reports whether name can identify an owner group.
func ValidGroupName(name string) bool { return card.ValidGroupName(name) }

// Group is one owner group as the hub lists it: a name and member emails.
type Group struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

// ListGroups returns the caller's groups, optionally filtered to one name.
func (c *Client) ListGroups(ctx context.Context, name string) ([]Group, error) {
	path := "/api/v1/groups"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	raw, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var env struct {
		Groups []Group `json:"groups"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("profile: decode groups: %w", err)
	}
	return env.Groups, nil
}

type circleMember struct {
	Email  string `json:"email"`
	Circle string `json:"circle"`
	Status string `json:"status"`
}

// IsGroupCircleMember reports whether email is an active member of the
// caller's circle named circle and of the caller's group named group. The
// caller is the circle/group owner; group membership on the hub already
// requires an active membership, and the circle is checked explicitly so a
// member of a different circle does not qualify.
func (c *Client) IsGroupCircleMember(ctx context.Context, circle, group, email string) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || !ValidGroupName(group) {
		return false, nil
	}
	groups, err := c.ListGroups(ctx, group)
	if err != nil {
		return false, err
	}
	inGroup := false
	for _, g := range groups {
		if g.Name != group {
			continue
		}
		for _, m := range g.Members {
			if strings.EqualFold(strings.TrimSpace(m), email) {
				inGroup = true
			}
		}
	}
	if !inGroup {
		return false, nil
	}
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/members", nil)
	if err != nil {
		return false, err
	}
	var env struct {
		Members []circleMember `json:"members"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false, fmt.Errorf("profile: decode members: %w", err)
	}
	for _, m := range env.Members {
		if strings.EqualFold(strings.TrimSpace(m.Email), email) &&
			strings.EqualFold(m.Status, "active") && strings.EqualFold(m.Circle, circle) {
			return true, nil
		}
	}
	// The owner is an active member of its own circle by definition, and the
	// hub admits the owner into its own groups.
	return false, nil
}

// IsMemberOf reports whether the caller has an active incoming membership
// from ownerEmail. The reverse view keeps the owner's circle name private.
func (c *Client) IsMemberOf(ctx context.Context, ownerEmail string) (bool, error) {
	raw, err := c.do(ctx, http.MethodGet, "/api/v1/members/of", nil)
	if err != nil {
		return false, err
	}
	var env struct {
		Of []struct {
			OwnerEmail string `json:"owner_email"`
			Status     string `json:"status"`
		} `json:"of"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false, fmt.Errorf("profile: decode incoming memberships: %w", err)
	}
	for _, m := range env.Of {
		if strings.EqualFold(m.OwnerEmail, ownerEmail) && m.Status == "active" {
			return true, nil
		}
	}
	return false, nil
}
