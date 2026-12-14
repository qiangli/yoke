package social

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/social/card"
)

// Link evidence belongs to the viewer. Never follow arbitrary card URLs or
// share the account client's bearer, cookies or redirects with a third party.
var githubUser = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)

func publicBacklink(ctx context.Context, transport http.RoundTripper, user, owner string) (bool, error) {
	endpoint := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/HEAD/README.md", user, user)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("public README returned %s", resp.Status)
	}
	const limit = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return false, fmt.Errorf("incomplete or oversized public README")
	}
	target := "https://niwota.info/" + url.PathEscape(owner)
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == target || line == "<"+target+">" || strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]("+target+")") {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) checkLink(ctx context.Context, owner, link string, transport http.RoundTripper) card.LinkProof {
	p := card.LinkProof{URL: link, State: "self-claimed"}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || owner == "" || owner == "." || owner == ".." {
		return p
	}
	var provider string
	switch strings.ToLower(u.Host) {
	case "www.facebook.com", "facebook.com":
		provider = "facebook"
	case "linkedin.com", "www.linkedin.com":
		provider = "linkedin"
	case "profiles.google.com", "accounts.google.com", "www.google.com":
		provider = "google"
	case "github.com":
		provider = "github"
	default:
		return p
	}
	ok, err := c.ProviderProof(ctx, owner, provider, link)
	if ok {
		p.State, p.Method = "verified", "sign-in"
		return p
	}
	if err != nil {
		p.Unavailable = true
	}
	if provider == "github" && u.RawQuery == "" && u.Fragment == "" && u.RawPath == "" {
		user := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
		if githubUser.MatchString(user) {
			found, err := publicBacklink(ctx, transport, user, owner)
			if found {
				p.State, p.Method, p.Unavailable = "verified", "backlink", false
			}
			if err != nil {
				p.Unavailable = true
			}
		}
	}
	return p
}

// VerifyLinks replaces all previous results, including on removal or failure.
func (c *Client) VerifyLinks(ctx context.Context, v *View, transport http.RoundTripper) error {
	v.Card.LinkProofs = nil
	if err := ValidateCard(v.Card); err != nil {
		return err
	}
	for _, link := range v.Card.Links {
		v.Card.LinkProofs = append(v.Card.LinkProofs, c.checkLink(ctx, v.ID, link, transport))
	}
	return ctx.Err()
}
