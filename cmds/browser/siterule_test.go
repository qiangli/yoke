package browsercmd

import (
	"context"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/browser"
	"github.com/qiangli/yoke/pkg/browser/solo"
	"github.com/qiangli/yoke/pkg/browser/wire"
)

// standIn is a browser with one page; it keeps every action it was given.
type standIn struct {
	browser.Client
	tabs, href string
	got        []string
}

func (s *standIn) Close() error { return nil }
func (s *standIn) Execute(_ context.Context, a wire.Action) (*wire.Result, error) {
	s.got = append(s.got, a.Type)
	switch a.Type {
	case wire.ActionTabs:
		return &wire.Result{Success: true, Data: s.tabs}, nil
	case wire.ActionEvaluate:
		return &wire.Result{Success: true, Data: s.href}, nil
	}
	return &wire.Result{Success: true, Content: "typed"}, nil
}

// type and select ask the site rule first; a sheet site is refused with the
// command that works, and nothing but reads reaches the browser.
func TestSiteRuleBeforeFill(t *testing.T) {
	oldClient, oldAsk := newBrowserClient, askSiteRule
	defer func() { newBrowserClient, askSiteRule = oldClient, oldAsk }()
	page := &standIn{}
	newBrowserClient = func(context.Context, string, string, int, solo.Config) (browser.Client, error) { return page, nil }
	askSiteRule = func(_ context.Context, u string) (siteVerdict, error) {
		if strings.HasPrefix(u, "https://forms.example.org/") {
			return siteVerdict{Route: "fill"}, nil
		}
		return siteVerdict{Route: "sheet", Reason: "Copy and paste by hand.", Next: "open-the-sheet"}, nil
	}
	for _, c := range []struct {
		mode, url string
		fills     bool
	}{
		{"probe", "https://social.example.net/new", false},
		{"probe", "https://forms.example.org/apply", true},
		{"probe", "http://127.0.0.1:1/form", true},
		{"probe", "https://localhost.example.net/", false},
		{"probe", "", false},
		{"live", "https://social.example.net/new", false},
		{"live", "https://forms.example.org/apply", true},
	} {
		for _, args := range [][]string{{"type", "#a", "hi"}, {"select", "#a", "hi"}} {
			*page = standIn{href: c.url, tabs: `[{"id":1,"url":"` + c.url + `","active":true,"driven":true},{"id":2,"url":"https://forms.example.org/other"}]`}
			out, errb, code := runTool(t, append([]string{"--mode", c.mode}, args...)...)
			filled := page.got[len(page.got)-1] == args[0]
			if filled != c.fills || (code == 0) != c.fills || !c.fills && (code != ExitSiteRule || !strings.Contains(out, "siterule:sheet") || !strings.Contains(errb, "fix: ")) {
				t.Errorf("%s %s %s: code=%d out=%q err=%q actions=%v", c.mode, args[0], c.url, code, out, errb, page.got)
			}
			for _, a := range page.got {
				if a == wire.ActionClick || a == wire.ActionKeyboardPress {
					t.Errorf("%s pressed something: %v", args[0], page.got)
				}
			}
		}
	}
}

// --url and --id pick the page that is asked about; two matches are a guess.
func TestSiteRuleAddressedTab(t *testing.T) {
	page := &standIn{tabs: `[{"id":1,"url":"https://a.example/x","driven":true},{"id":2,"url":"https://b.example/x"}]`}
	for _, c := range []struct {
		a    wire.Action
		want string
	}{
		{wire.Action{}, "https://a.example/x"},
		{wire.Action{TabID: 2}, "https://b.example/x"},
		{wire.Action{MatchURL: "B.EXAMPLE"}, "https://b.example/x"},
		{wire.Action{MatchURL: "/x"}, ""},
		{wire.Action{MatchURL: "none"}, ""},
	} {
		if got := addressedURL(context.Background(), page, "live", c.a); got != c.want {
			t.Errorf("%+v: %q, want %q", c.a, got, c.want)
		}
	}
}
