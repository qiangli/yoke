package weave

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/appserver"
)

func gatewayRoomVerb(verb string) bool {
	switch verb {
	case "room_list", "room_read", "room_post":
		return true
	}
	return false
}

func authenticRoomDirective(ev Event, d gatewayDirective) bool {
	// Ordinary task-event writes have random IDs and cannot mint a gateway
	// directive. The gateway stamps both the author and this event ID.
	if ev.Author == "" || d.IdempotencyKey == "" || d.Args.ClientID == "" {
		return false
	}
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+ev.Author+":"+d.IdempotencyKey))
	task := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+ev.Author+":"+d.IdempotencyKey))
	return ev.ID == id.String() && d.TaskID == task.String()
}

type gatewayRoomGrants struct {
	Owner   string
	Members []struct{ Email, Circle string }
	Groups  map[string][]string
	Apps    map[string][]appserver.Audience
}

func (g gatewayRoomGrants) admits(member string) bool {
	if member == "" {
		return false
	}
	if strings.EqualFold(g.Owner, member) {
		return true
	}
	for _, candidate := range g.Members {
		if !strings.EqualFold(candidate.Email, member) {
			continue
		}
		var groups []string
		for group, emails := range g.Groups {
			if slices.ContainsFunc(emails, func(email string) bool { return strings.EqualFold(email, member) }) {
				groups = append(groups, group)
			}
		}
		for _, rule := range g.Apps["meet"] {
			// A stored rule with no selectors admits any active member.
			if rule.Empty() || rule.AdmitsMember(candidate.Circle, groups, member) {
				return true
			}
		}
		return false
	}
	return false
}

func gatewayRoomAdmitted(ctx context.Context, member string) bool {
	// Recheck the current app audience at execution, including after a room
	// directive has waited on the task feed. An unavailable issuer grants
	// nothing. Credentials are used only at their configured origin.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	for _, source := range fleet.HostGrantSources() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(source.Base, "/")+"/api/v1/hosts/self/grants", nil)
		if err != nil {
			continue
		}
		req.Header.Set("Authorization", "Bearer "+source.Token)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		var grants gatewayRoomGrants
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&grants)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && err == nil && grants.admits(member) {
			return true
		}
	}
	return false
}
