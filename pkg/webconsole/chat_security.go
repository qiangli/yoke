// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
)

const (
	scopeTodayChatRead  = "today.chat.read"
	scopeTodayChatWrite = "today.chat.write"
)

func isWebSocketUpgrade(r *http.Request) bool {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return true
	}
	for _, tok := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			return true
		}
	}
	return false
}

// checkChatOriginAndHost validates that r targets one of the console's own
// served Hosts (blocking DNS rebinding even when Origin matches Host) and that
// Origin, when present — or always on WebSocket upgrades — matches the exact
// scheme, host and port of the console.
func checkChatOriginAndHost(r *http.Request, allowedHosts []string) error {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if host == "" {
		return fmt.Errorf("chat refused: missing Host header")
	}
	allowed := false
	for _, h := range allowedHosts {
		if strings.EqualFold(strings.TrimSpace(h), host) {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("chat refused: unrecognized Host %q", r.Host)
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		if isWebSocketUpgrade(r) {
			return fmt.Errorf("chat refused: missing Origin header on upgrade")
		}
		return nil
	}
	if strings.EqualFold(origin, "null") {
		return fmt.Errorf("chat refused: null Origin is not allowed")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("chat refused: invalid Origin %q", origin)
	}
	wantScheme := "http"
	if r.TLS != nil {
		wantScheme = "https"
	}
	if !strings.EqualFold(u.Scheme, wantScheme) || !strings.EqualFold(u.Host, host) {
		return fmt.Errorf("chat refused: Origin %q does not match %s://%s", origin, wantScheme, host)
	}
	return nil
}

// resolveChatTarget always returns the fixed assistant seat. Query or fragment
// parameters (target, token, agent, to) are ignored.
func resolveChatTarget(_ *http.Request) string {
	return "assistant"
}

// checkChatDeviceScope enforces explicit opt-in scopes for paired devices and
// refuses every request that arrived through the hosted relay. Reading never
// implies writing.
func checkChatDeviceScope(r *http.Request, scopes []string, write bool) error {
	if coopauth.ArrivedViaCloud(r) {
		return fmt.Errorf("chat refused: requests through the hosted relay are not allowed")
	}
	need := scopeTodayChatRead
	if write {
		need = scopeTodayChatWrite
	}
	if !slices.Contains(scopes, need) {
		return fmt.Errorf("chat refused: missing required scope %q", need)
	}
	return nil
}

// validateChatMessageIsMail accepts chat text as plain mail to the assistant
// seat. Chat text never answers an approval or runs as a command.
func validateChatMessageIsMail(text string) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("chat message cannot be empty")
	}
	return nil
}
