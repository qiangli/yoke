package ask

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/secrets"
	"github.com/spf13/cobra"
)

func decideHubApproval(cmd *cobra.Command, hub, ownerSecret, id, digest, decision string, asJSON bool) error {
	if hub == "" || ownerSecret == "" || digest == "" {
		return errors.New("approve: a hub decision needs --hub, --owner-secret and the approval digest in --token")
	}
	u, err := url.Parse(hub)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost"))) {
		return errors.New("approve: invalid hub URL")
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	ctx := cmd.Context()
	vault, err := (secrets.Config{}).ResolveContext(ctx)
	if err != nil {
		return errors.New("approve: could not open bashy secret")
	}
	vault.HTTP = client
	owner, err := vault.GetContext(ctx, ownerSecret)
	if err != nil || owner == "" {
		return errors.New("approve: could not read the owner credential from bashy secret")
	}
	body, err := json.Marshal(map[string]string{
		"grant": "decide", "approval_id": id, "digest": digest, "decision": decision,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(hub, "/")+"/api/v1/tokens", bytes.NewReader(body))
	if err != nil {
		return errors.New("approve: could not build the hub decision")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+owner)
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("approve: could not send the hub decision")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("approve: hub rejected the decision (HTTP %d)", resp.StatusCode)
	}
	var result struct {
		ID    string `json:"approval_id"`
		State string `json:"state"`
	}
	expected := map[string]string{"approve": "approved", "deny": "denied"}[decision]
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil || result.ID != id || result.State != expected {
		return errors.New("approve: the hub returned an invalid decision")
	}
	if asJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), result.State, result.ID)
	return err
}
