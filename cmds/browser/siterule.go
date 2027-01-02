// `browser type` and `select` first ask `bashy apps may-fill` whether the page's
// site allows an agent to fill it. Only `fill` goes on.
package browsercmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// ExitSiteRule: the site does not allow this fill; the person pastes.
const ExitSiteRule = 8

var newBrowserClient = clientForMode

type siteVerdict struct {
	Route  string   `json:"route"`
	Reason string   `json:"reason"`
	Next   string   `json:"next_command"`
	Steps  []string `json:"steps,omitempty"`
}

var askSiteRule = func(ctx context.Context, page string) (v siteVerdict, err error) {
	bashy := os.Getenv("BASHY_SELF")
	if bashy == "" {
		bashy = "bashy"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute) // the first run compiles
	defer cancel()
	out, err := exec.CommandContext(ctx, bashy, "apps", "may-fill", page, "--json").Output()
	if err == nil {
		err = json.Unmarshal(out, &v)
	}
	return v, err
}

// addressedURL is the address of the page the action would fill, or "".
func addressedURL(ctx context.Context, c urlReader, mode string, a wire.Action) string {
	if mode != "live" {
		res, err := c.Execute(ctx, wire.Action{Type: wire.ActionEvaluate, Script: "location.href"})
		if err != nil || res == nil || !res.Success {
			return ""
		}
		return res.Data
	}
	res, err := c.Execute(ctx, wire.Action{Type: wire.ActionTabs, TabAction: "list", Agent: a.Agent, Chat: a.Chat})
	if err != nil || res == nil {
		return ""
	}
	var tabs []struct {
		ID     int    `json:"id"`
		URL    string `json:"url"`
		Title  string `json:"title"`
		Active bool   `json:"active"`
		Driven bool   `json:"driven"`
	}
	if json.Unmarshal([]byte(res.Data), &tabs) != nil {
		return ""
	}
	addressed := a.TabID > 0 || a.MatchURL != "" || a.MatchTitle != ""
	var driven, active []string
	for _, t := range tabs {
		match := addressed && (a.TabID == 0 || t.ID == a.TabID) &&
			strings.Contains(strings.ToLower(t.URL), strings.ToLower(a.MatchURL)) &&
			strings.Contains(strings.ToLower(t.Title), strings.ToLower(a.MatchTitle))
		if match || !addressed && t.Driven {
			driven = append(driven, t.URL)
		}
		if !addressed && t.Active {
			active = append(active, t.URL)
		}
	}
	if len(driven) == 0 {
		driven = active // the extension falls back to the tab in front
	}
	if len(driven) != 1 {
		return "" // cannot tell which page: never fill by guess
	}
	return driven[0]
}

// ownPage: pages of this computer are not a website with rules.
func ownPage(page string) bool {
	u, err := url.Parse(page)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "file", "data", "about":
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// siteRuleGate reports whether a fill must not happen, having said why.
func siteRuleGate(rc *tool.RunContext, ctx context.Context, c urlReader, mode string, a wire.Action, asJSON bool) (int, bool) {
	if a.Type != wire.ActionType && a.Type != wire.ActionSelect {
		return 0, false
	}
	page := addressedURL(ctx, c, mode, a)
	if ownPage(page) {
		return 0, false
	}
	v := siteVerdict{Reason: "The address of the page could not be read.", Next: "bashy browser --mode live tabs"}
	if page != "" {
		got, err := askSiteRule(ctx, page)
		switch {
		case err != nil:
			v = siteVerdict{Reason: "The site rule could not be read: " + err.Error(), Next: "bashy apps may-fill '" + strings.ReplaceAll(page, "'", `'\''`) + "' --json"}
		case got.Route == "fill":
			return 0, false
		default:
			v = got
		}
	}
	if v.Route != "api" {
		v.Route = "sheet"
	}
	if asJSON {
		_ = writeJSON(rc, map[string]any{
			"success": false, "content": "siterule:" + v.Route, "outcome_class": "site_rule", "url": page,
			"route": v.Route, "reason": v.Reason, "next_command": v.Next, "steps": v.Steps,
		})
		return ExitSiteRule, true
	}
	fmt.Fprintln(rc.Out, "siterule:"+v.Route)
	fmt.Fprintf(rc.Err, "browser: not filled. %s\nbrowser: fix: %s\n", v.Reason, v.Next)
	for _, s := range v.Steps {
		fmt.Fprintln(rc.Err, "browser: "+s)
	}
	return ExitSiteRule, true
}
