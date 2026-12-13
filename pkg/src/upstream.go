package src

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

func upstreamPath(home string) string { return filepath.Join(SrcDir(home), "upstreams.json") }
func configuredUpstreams(home string) (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	b, err := os.ReadFile(upstreamPath(home))
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("src: corrupt upstreams: %w", err)
	}
	return m, nil
}
func ConfiguredUpstream(home, repo string) (string, error) {
	if _, err := remoteFor(repo); err != nil {
		return "", err
	}
	return PromotionUpstream(home, repo)
}

// PromotionUpstream reads an explicitly configured app destination. Unlike
// source acquisition, shaping may promote any registered app. This does not
// add the app to the source-fetch allowlist.
func PromotionUpstream(home, app string) (string, error) {
	if err := promotionAppName(app); err != nil {
		return "", err
	}
	repo := app
	m, err := configuredUpstreams(home)
	if err != nil {
		return "", err
	}
	var tiers map[string]string
	if len(m[repo]) == 0 {
		return "", nil
	}
	if m[repo][0] == '"' {
		var u string
		err = json.Unmarshal(m[repo], &u)
		return u, err
	}
	err = json.Unmarshal(m[repo], &tiers)
	return tiers["upstream"], err
}

// ConfiguredTier returns a named promotion destination. The upstream tier
// falls back to the installation seed or canonical origin.
func ConfiguredTier(home, repo, tier string) (string, error) {
	if _, err := remoteFor(repo); err != nil {
		return "", err
	}
	return PromotionTier(home, repo, tier)
}

// PromotionTier resolves a shaped app destination. Only allowlisted source
// repositories have a seed/canonical fallback; other apps must be explicit.
func PromotionTier(home, repo, tier string) (string, error) {
	if err := promotionAppName(repo); err != nil {
		return "", err
	}
	if tier != "org" && tier != "upstream" && tier != "fork" {
		return "", fmt.Errorf("src: unknown tier %q (choose org, upstream or fork)", tier)
	}
	if tier == "upstream" {
		u, err := PromotionUpstream(home, repo)
		if err != nil || u != "" {
			return u, err
		}
		if _, err := remoteFor(repo); err != nil {
			return "", nil
		}
		if u = seedOrigin(home, repo); u != "" {
			return u, nil
		}
		return remoteFor(repo)
	}
	m, err := configuredUpstreams(home)
	if err != nil {
		return "", err
	}
	var tiers map[string]string
	if len(m[repo]) == 0 || m[repo][0] == '"' {
		return "", nil
	}
	err = json.Unmarshal(m[repo], &tiers)
	return tiers[tier], err
}
func SetUpstream(home, repo, origin string) error { return SetTier(home, repo, "upstream", origin) }
func SetTier(home, repo, tier, origin string) error {
	if _, err := remoteFor(repo); err != nil {
		return err
	}
	return SetPromotionTier(home, repo, tier, origin)
}

// SetPromotionTier configures a shaped app's explicit Git destination using
// the existing tier store. It grants no permission to src fetch that app.
func SetPromotionTier(home, repo, tier, origin string) error {
	if err := promotionAppName(repo); err != nil {
		return err
	}
	if tier != "org" && tier != "upstream" && tier != "fork" {
		return fmt.Errorf("src: unknown tier %q (choose org, upstream or fork)", tier)
	}
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return fmt.Errorf("src: upstream URL or path is required")
	}
	if !strings.Contains(origin, "://") && !strings.HasPrefix(origin, "git@") {
		p, err := filepath.Abs(origin)
		if err != nil {
			return err
		}
		origin = p
	}
	return writeTiers(home, repo, map[string]string{tier: origin})
}

// tiersOf decodes one upstreams.json record: the legacy bare string (the
// upstream alone) or the keyed form.
func tiersOf(raw json.RawMessage) (map[string]string, error) {
	tiers := map[string]string{}
	if len(raw) == 0 {
		return tiers, nil
	}
	if raw[0] == '"' {
		var u string
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, err
		}
		tiers["upstream"] = u
		return tiers, nil
	}
	if err := json.Unmarshal(raw, &tiers); err != nil {
		return nil, err
	}
	return tiers, nil
}

// writeTiers merges set into repo's upstreams.json record and replaces the
// file atomically. An empty value deletes its key; a record left empty is
// removed. A record holding the upstream alone keeps the legacy bare-string
// form.
func writeTiers(home, repo string, set map[string]string) error {
	m, err := configuredUpstreams(home)
	if err != nil {
		return err
	}
	tiers, err := tiersOf(m[repo])
	if err != nil {
		return err
	}
	for k, v := range set {
		if v == "" {
			delete(tiers, k)
		} else {
			tiers[k] = v
		}
	}
	switch {
	case len(tiers) == 0:
		delete(m, repo)
	case len(tiers) == 1 && tiers["upstream"] != "":
		m[repo], err = json.Marshal(tiers["upstream"])
	default:
		m[repo], err = json.Marshal(tiers)
	}
	if err != nil {
		return err
	}
	if err = os.MkdirAll(SrcDir(home), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := upstreamPath(home) + ".tmp"
	if err = os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, upstreamPath(home))
}

func promotionAppName(app string) error {
	if app == "" || app == "." || app == ".." || strings.ContainsAny(app, "/\\\x00") {
		return fmt.Errorf("src: invalid promotion app name %q", app)
	}
	return nil
}

func originFor(home, repo string) (string, error) {
	if strings.Contains(repo, "/") {
		origin, err := remoteFor(repo)
		if err != nil {
			return "", err
		}
		if seed := seedOrigin(home, repo); seed != "" {
			return seed, nil
		}
		if alias, ok := aliasForPath(repo); ok && allowedRepos[alias] == origin {
			if seed := seedOrigin(home, alias); seed != "" {
				return seed, nil
			}
		}
		return origin, nil
	}
	// A user-declared private repo (fetch --from) has exactly one origin:
	// the upstream recorded with the declaration. It has no seed and no
	// canonical remote, and it never widens the OSS allowlist.
	if up, private, err := declaredRecord(home, repo); err != nil {
		return "", err
	} else if private {
		if up == "" {
			return "", fmt.Errorf("src: %q has no upstream remote", repo)
		}
		return up, nil
	}
	u, err := ConfiguredUpstream(home, repo)
	if err != nil {
		return "", err
	}
	if u != "" {
		return u, nil
	}
	if s := seedOrigin(home, repo); s != "" {
		return s, nil
	}
	return remoteFor(repo)
}
func newUpstreamCmd() *cobra.Command {
	c := &cobra.Command{Use: "upstream", Short: "Configure this installation's source upstream"}
	tier := "upstream"
	set := &cobra.Command{Use: "set <repo> <url-or-path>", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, a []string) error {
		if err := SetTier("", a[0], tier, a[1]); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s %s: %s\n", tier, a[0], a[1])
		return nil
	}}
	set.Flags().StringVar(&tier, "tier", "upstream", "destination tier: org, upstream or fork")
	c.AddCommand(set)
	showTier := ""
	show := &cobra.Command{Use: "show [repo]", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, a []string) error {
		names := AllowedRepos()
		if len(a) > 0 {
			names = []string{a[0]}
		}
		for _, n := range names {
			u, err := ConfiguredUpstream("", n)
			if showTier != "" {
				u, err = ConfiguredTier("", n, showTier)
			}
			if err != nil {
				return err
			}
			if u == "" {
				u = "(not configured)"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", n, u)
		}
		return nil
	}}
	show.Flags().StringVar(&showTier, "tier", "", "show a destination tier: org, upstream or fork")
	c.AddCommand(show)
	return c
}
