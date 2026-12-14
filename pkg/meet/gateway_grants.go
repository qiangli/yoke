package meet

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/appserver"
)

type gatewayRoomGrants struct {
	Owner   string
	Members []struct{ Email, Circle string }
	Groups  map[string][]string
	Apps    map[string][]appserver.Audience
}

func (g gatewayRoomGrants) admits(app, member string) bool {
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
		for _, rule := range g.Apps[app] {
			// A stored rule with no selectors admits any active member.
			if rule.Empty() || rule.AdmitsMember(candidate.Circle, groups, member) {
				return true
			}
		}
		return false
	}
	return false
}

// GatewayRoomAdmitted checks the current Meet audience on the hosting outpost.
func GatewayRoomAdmitted(ctx context.Context, member string) bool {
	admitted, _ := GatewayAppAdmission(ctx, "meet", member)
	return admitted
}

// GatewayAppAdmission checks the paired grant sources and identifies the owner.
func GatewayAppAdmission(ctx context.Context, app, member string) (admitted, owner bool) {
	return gatewayGrant(ctx, app, member, "")
}

// GatewayCircleAdmitted requires both grants from the same current issuer.
func GatewayCircleAdmitted(ctx context.Context, member, circle string) bool {
	if circle == "" || circle == "public" || circle == "owner" {
		return false
	}
	ok, _ := gatewayGrant(ctx, "bashy-mcp", member, circle)
	return ok
}

func (g gatewayRoomGrants) includes(member, circle string) bool {
	for _, m := range g.Members {
		if strings.EqualFold(m.Email, member) {
			if group, ok := strings.CutPrefix(circle, "group:"); ok {
				return slices.ContainsFunc(g.Groups[group], func(email string) bool { return strings.EqualFold(email, member) })
			}
			return m.Circle == circle
		}
	}
	return false
}

func gatewayGrant(ctx context.Context, app, member, circle string) (bool, bool) {
	member = strings.TrimSpace(member)
	if member == "" {
		return false, false
	}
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
		if resp.StatusCode == http.StatusOK && err == nil && grants.admits(app, member) && (circle == "" || grants.includes(member, circle)) {
			return true, strings.EqualFold(grants.Owner, member)
		}
	}
	return false, false
}
