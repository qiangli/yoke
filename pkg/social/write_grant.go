package social

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/outpostagent"
	"github.com/qiangli/yoke/pkg/secrets"
)

const profileScope = "profile:write"

var (
	approvalID = regexp.MustCompile(`^appr-[A-Za-z0-9_-]{1,96}$`)
	digest     = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

type profileApproval struct {
	ID     string `json:"approval_id"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}

type approvalPending struct{ key, digest string }

func (e approvalPending) Error() string {
	return fmt.Sprintf("pending: profile:write needs owner approval %s (digest %s, bashy approve)", e.key, e.digest)
}

func (e approvalPending) ExitCode() int { return weavecli.ExitInputRequired }

func scopedWriteError(err error) error {
	if err == nil {
		return nil
	}
	var api *APIError
	if errors.As(err, &api) {
		switch api.Code {
		case "token_expired", "token_revoked":
			return &APIError{Status: api.Status, Code: api.Code, Message: "profile write grant is no longer active"}
		}
		return &APIError{Status: api.Status, Code: "profile_write_failed", Message: "the hub refused the scoped write"}
	}
	return errors.New("profile: scoped write could not reach the hub")
}

func inactiveGrant(err error) bool {
	var api *APIError
	return errors.As(err, &api) && (api.Status == http.StatusUnauthorized ||
		api.Code == "token_expired" || api.Code == "token_revoked")
}

func (c *Client) putPairedProfile(ctx context.Context, p Profile, etag string) (Profile, error) {
	if p.ID == "" || etag == "" {
		return Profile{}, errors.New("profile: the hub omitted the profile ID or ETag")
	}
	// The opaque profile ID names the owner. The pairing credential fingerprint
	// changes on re-pair even if the machine name is reused.
	pairing := sha256.Sum256([]byte(c.Token))
	slot := sha256.Sum256([]byte(outpostagent.Origin(c.BaseURL) + "\x00" + p.ID + "\x00" + string(pairing[:])))
	name := fmt.Sprintf("profile-write-%x", slot[:24])

	dir, err := os.UserConfigDir()
	if err != nil {
		return Profile{}, errors.New("profile: no config directory for the grant lock")
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		dir = xdg
	}
	dir = filepath.Join(dir, "bashy", "profile-grants")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Profile{}, errors.New("profile: could not prepare the grant lock")
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(dir, name+".lock"), 30*time.Second, lockfile.Holder{Name: "profile"})
	if err != nil {
		return Profile{}, errors.New("profile: could not acquire the grant lock")
	}
	defer lock.Release()

	vault, vaultErr := (secrets.Config{}).ResolveContext(ctx)
	if vaultErr == nil {
		vault.HTTP = AccountHTTPClient()
		cached, err := vault.GetContext(ctx, name)
		switch {
		case err == nil && cached != "":
			out, _, err := c.putSelf(ctx, p, etag, cached)
			if !inactiveGrant(err) {
				return out, err
			}
			if err := vault.DeleteContext(ctx, name); err != nil {
				return Profile{}, errors.New("profile: could not clear the inactive write grant from bashy secret")
			}
		case err != nil && !errors.Is(err, secrets.ErrSecretNotFound):
			vaultErr = err
		}
	}

	out, _, err := c.PutSelf(ctx, p, etag)
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusForbidden || api.Code != "insufficient_scope" {
		return out, err
	}

	approval, err := c.openProfileGrant(ctx)
	if err != nil {
		return Profile{}, err
	}
	switch approval.State {
	case "pending":
		return Profile{}, approvalPending{key: approval.ID, digest: approval.Digest}
	case "denied":
		return Profile{}, fmt.Errorf("profile: owner denied profile:write approval %s", approval.ID)
	case "approved":
	case "redeemed":
		return Profile{}, errors.New("profile: the write grant was already redeemed and is missing from bashy secret")
	default:
		return Profile{}, errors.New("profile: the hub returned an invalid approval state")
	}
	if vaultErr != nil {
		return Profile{}, errors.New("profile: configure bashy secret before redeeming the approved write grant")
	}

	request := struct {
		Grant  string `json:"grant"`
		ID     string `json:"approval_id"`
		Digest string `json:"digest"`
	}{"redeem", approval.ID, approval.Digest}
	raw, hdr, err := c.doH(ctx, http.MethodPost, "/api/v1/tokens", request, nil)
	if err != nil || !strings.Contains(hdr.Get("Cache-Control"), "no-store") {
		return Profile{}, errors.New("profile: could not redeem the approved write grant")
	}
	var grant struct {
		Token   string    `json:"token"`
		Scopes  []string  `json:"scopes"`
		Expires time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &grant); err != nil || grant.Token == "" || len(grant.Scopes) != 1 ||
		grant.Scopes[0] != profileScope || grant.Expires.IsZero() {
		return Profile{}, errors.New("profile: the hub returned an invalid write grant")
	}
	if err := vault.PutContext(ctx, []secrets.Item{{Name: name, Value: grant.Token}}); err != nil {
		return Profile{}, errors.New("profile: could not save the redeemed write grant in bashy secret")
	}
	out, _, err = c.putSelf(ctx, p, etag, grant.Token)
	if inactiveGrant(err) {
		if clearErr := vault.DeleteContext(ctx, name); clearErr != nil {
			return Profile{}, errors.New("profile: could not clear the inactive write grant from bashy secret")
		}
	}
	return out, err
}

func (c *Client) openProfileGrant(ctx context.Context) (profileApproval, error) {
	var approval profileApproval
	raw, err := c.do(ctx, http.MethodPost, "/api/v1/tokens", map[string]string{
		"grant": "request", "scope": profileScope,
	})
	if err != nil {
		return approval, errors.New("profile: could not open or look up the owner approval")
	}
	if err := json.Unmarshal(raw, &approval); err != nil ||
		!approvalID.MatchString(approval.ID) || !digest.MatchString(approval.Digest) {
		return approval, errors.New("profile: the hub returned an invalid approval")
	}
	return approval, nil
}
