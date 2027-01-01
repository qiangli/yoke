package sphere

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/spf13/cobra"
)

func TestChatSendWithPairedContactBook(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "BASHY_HOME"} {
		t.Setenv(name, home)
	}
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	// The sender is the owner: no agent signal at all, also when the test
	// itself is started from inside an agent session.
	for _, key := range append(fleet.MarkerEnvs(),
		"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID") {
		t.Setenv(key, "")
	}

	f := cloudboxfake.New(t)
	const sender = "sender@example.invalid"
	const recipient = "recipient@example.invalid"
	from := f.AddOwner(sender)
	to := f.AddOwner(recipient)
	senderPairing := f.PairHost(t, from, "sender-desk")
	f.PairHost(t, to, "recipient-desk")
	key := f.RegisterChatPeer(t, "sender-desk", "sender-peer", "/dns/sender.example.invalid")
	f.RegisterChatPeer(t, "recipient-desk", "recipient-peer", "/dns/recipient.example.invalid")
	f.SeedProfile(recipient, social.Profile{ID: "recipient-profile", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{
		"team": {DisplayName: "Circle Contact"},
	}})
	ctx := context.Background()
	member := &boundary.Client{BaseURL: f.URL(), Token: to, HTTP: f.Master.Client()}
	raw, err := member.Do(ctx, http.MethodPost, "/api/v1/members", map[string]any{"email": sender, "circle": "team", "notify": false})
	if err != nil {
		t.Fatal(err)
	}
	var invite struct{ Invitation struct{ ID string } }
	if err := json.Unmarshal(raw, &invite); err != nil || invite.Invitation.ID == "" {
		t.Fatal("missing fixture membership invitation")
	}
	member.Token = from
	if _, err := member.Do(ctx, http.MethodPost, "/api/v1/member/invitations/"+invite.Invitation.ID+"/accept",
		map[string]string{"circle": "team"}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(home, "outpost", "agent.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	pairing, err := json.Marshal(map[string]any{"cloudbox": map[string]string{
		"portal_url": f.URL(), "token": senderPairing, "owner_email": sender,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pairing, 0o600); err != nil {
		t.Fatal(err)
	}

	sync := contacts.NewContactsCmd()
	var out bytes.Buffer
	sync.SetOut(&out)
	sync.SetArgs([]string{"sync", "--json"})
	if err := sync.ExecuteContext(ctx); err != nil || !strings.Contains(out.String(), "Circle Contact") {
		t.Fatalf("paired contact sync did not get the selected card: %v", err)
	}

	// The local daemon boundary receives the normal mesh command. Its fixture
	// performs the public ticket exchange and checks the signed peer binding.
	sent := false
	chat := newChatCommand(contacts.ChatAddress, contacts.AuthorizeChat, func(cmd *cobra.Command, args ...string) error {
		if len(args) != 6 || args[0] != "chat" || args[1] != "send" || args[4] != recipient || args[5] != "hello" {
			return errors.New("unexpected chat dispatch")
		}
		base, credential, paired := fleet.ResolveSocialAccount("", "")
		if !paired || base != f.URL() || credential != senderPairing {
			return errors.New("chat did not select the pairing")
		}
		client := &boundary.Client{BaseURL: base, Token: credential, HTTP: social.AccountHTTPClient()}
		raw, err := client.Do(cmd.Context(), http.MethodPost, "/api/v1/peer/chat-ticket", map[string]string{"to": args[4]})
		if err != nil {
			return err
		}
		var target struct {
			Ticket string
			Peer   struct {
				ID    string `json:"peer_id"`
				Addrs []string
			}
		}
		if err := json.Unmarshal(raw, &target); err != nil || target.Peer.ID != "recipient-peer" || len(target.Peer.Addrs) == 0 {
			return errors.New("invalid ticket destination")
		}
		parts := strings.Split(target.Ticket, ".")
		if len(parts) != 3 {
			return errors.New("invalid ticket")
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), sig) {
			return errors.New("invalid ticket signature")
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return err
		}
		var claims map[string]any
		if err := json.Unmarshal(payload, &claims); err != nil || claims["aud"] != "chat:"+recipient ||
			claims["sub"] != sender || claims["peer_id"] != "sender-peer" {
			return fmt.Errorf("invalid chat ticket claims")
		}
		sent = true
		return nil
	})
	chat.SetArgs([]string{"send", "Circle Contact", "hello"})
	if err := chat.ExecuteContext(ctx); err != nil || !sent {
		t.Fatalf("paired chat dispatch failed: %v", err)
	}
}
