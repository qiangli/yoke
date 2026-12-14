package social

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"
)

const signInRoute = "/api/v1/profile/sign-in"

var consentHosts = map[string]string{
	"facebook": "www.facebook.com",
	"github":   "github.com",
	"google":   "accounts.google.com",
	"linkedin": "www.linkedin.com",
}

// ProviderConsent is an owner-scoped sign-in request. The hub handles the
// OAuth callback. No provider credentials pass through this client.
type ProviderConsent struct {
	ID         string `json:"id"`
	Provider   string `json:"provider"`
	Status     string `json:"status"`
	ConsentURL string `json:"consent_url,omitempty"`
	Link       string `json:"link,omitempty"`
}

func checkProvider(provider string) error {
	if consentHosts[provider] == "" {
		return errors.New("unknown sign-in provider; choose facebook, github, google or linkedin")
	}
	return nil
}

// StartProvider requests the provider's consent URL without opening it.
func (c *Client) StartProvider(ctx context.Context, provider string) (ProviderConsent, error) {
	return c.providerConsent(ctx, provider, "")
}

func (c *Client) providerConsent(ctx context.Context, provider, id string) (ProviderConsent, error) {
	if err := checkProvider(provider); err != nil {
		return ProviderConsent{}, err
	}
	var raw json.RawMessage
	var err error
	if id == "" {
		raw, err = c.do(ctx, http.MethodPost, signInRoute, map[string]string{"provider": provider})
	} else {
		q := url.Values{"provider": {provider}, "id": {id}}
		raw, err = c.do(ctx, http.MethodGet, signInRoute+"?"+q.Encode(), nil)
	}
	if err != nil {
		return ProviderConsent{}, err
	}
	var r ProviderConsent
	invalid := errors.New("invalid hub sign-in response; restart sign-in with the selected provider")
	if json.Unmarshal(raw, &r) != nil || r.Provider != provider || strings.TrimSpace(r.ID) == "" ||
		(id != "" && r.ID != id) || (id == "" && r.Status != "pending") {
		return ProviderConsent{}, invalid
	}
	switch r.Status {
	case "pending":
		u, err := url.Parse(r.ConsentURL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Host != consentHosts[provider] || r.Link != "" {
			return ProviderConsent{}, invalid
		}
	case "linked":
		u, err := url.Parse(r.Link)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || r.ConsentURL != "" {
			return ProviderConsent{}, invalid
		}
	case "denied", "expired":
		return ProviderConsent{}, fmt.Errorf("provider sign-in %s; start a fresh request to try again", r.Status)
	default:
		return ProviderConsent{}, invalid
	}
	return r, nil
}

// ProviderProof asks the trusted hub for a current binding. A sign-in receipt
// supplied by the author of a card cannot establish this binding.
func (c *Client) ProviderProof(ctx context.Context, owner, provider, link string) (bool, error) {
	if err := checkProvider(provider); err != nil {
		return false, err
	}
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(link) == "" {
		return false, errors.New("missing owner or link; check the exact URL on a resolved profile")
	}
	query := map[string]string{"owner": owner, "provider": provider, "link": link}
	raw, err := c.do(ctx, http.MethodPost, "/api/v1/profile/link-proof", query)
	if err != nil {
		return false, err
	}
	var result struct {
		Owner, Provider, Link string
		Verified              *bool
	}
	if json.Unmarshal(raw, &result) != nil || result.Owner != owner || result.Provider != provider ||
		result.Link != link || result.Verified == nil {
		return false, errors.New("hub proof does not match the requested account link; recheck the profile")
	}
	return *result.Verified, nil
}

func newProviderCmd(client func() (*Client, error), asJSON, dryRun *bool) *cobra.Command {
	var id string
	cmd := &cobra.Command{
		Use: "sign-in PROVIDER", Short: "Start provider consent or retrieve the owner's linked account",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			provider := args[0]
			if err := checkProvider(provider); err != nil {
				return err
			}
			if cmd.Flags().Changed("request") && strings.TrimSpace(id) == "" {
				return errors.New("empty request ID; pass the ID returned by sign-in")
			}
			out := cmd.OutOrStdout()
			if *dryRun {
				return json.NewEncoder(out).Encode(map[string]any{"dry_run": true, "provider": provider, "id": id})
			}
			c, err := client()
			if err != nil {
				return err
			}
			r, err := c.providerConsent(cmd.Context(), provider, id)
			if err != nil {
				return err
			}
			if *asJSON {
				return json.NewEncoder(out).Encode(r)
			}
			if r.Status == "linked" {
				_, err = fmt.Fprintf(out, "%s linked %s\n", provider, r.Link)
			} else {
				_, err = fmt.Fprintf(out, "Provider consent: %s\nRequest: %s\n", r.ConsentURL, r.ID)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&id, "request", "", "retrieve a sign-in request after provider consent")
	return cmd
}
