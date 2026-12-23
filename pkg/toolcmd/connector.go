package toolcmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// An account connector (Gmail, Drive, Calendar) is an MCP server the vendor
// loads after the session starts. Claude can answer before it is there, or
// without it when the account has none, and still reports success (measured
// 2026-12-23, claude 2.1.355). So a command that allows MCP tools succeeds
// only when one of them returned a result.

// connectorTools is the MCP tools (mcp__SERVER__TOOL, or a whole mcp__SERVER)
// an argv allows.
func connectorTools(argv []string) []string {
	var out []string
	for i, a := range argv {
		flag, value, joined := strings.Cut(a, "=")
		if flag != "--allowedTools" && flag != "--allowed-tools" {
			continue
		}
		values := []string{value}
		if !joined {
			values = nil
			for _, v := range argv[i+1:] {
				if strings.HasPrefix(v, "-") {
					break
				}
				values = append(values, v)
			}
		}
		for _, v := range values {
			for _, name := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
				if strings.HasPrefix(name, "mcp__") {
					out = append(out, strings.TrimSuffix(name, "__*"))
				}
			}
		}
	}
	return out
}

// checkConnectorEvents refuses a connector argv whose output would not show
// whether the connector was used.
func checkConnectorEvents(argv []string) error {
	if len(connectorTools(argv)) == 0 || slices.Contains(argv, "--output-format=stream-json") {
		return nil
	}
	if i := slices.Index(argv, "--output-format"); i >= 0 && i+1 < len(argv) && argv[i+1] == "stream-json" {
		return nil
	}
	return errors.New("it allows account connector tools (mcp__…), and only an event stream shows whether the connector answered; use --output-format stream-json --verbose")
}

// connectorAnswered reports whether an allowed MCP tool returned a result
// that is not an error.
func connectorAnswered(allowed []string, out string) bool {
	calls := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		var ev struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		var parts []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			ToolUseID string `json:"tool_use_id"`
			IsError   bool   `json:"is_error"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || json.Unmarshal(ev.Message.Content, &parts) != nil {
			continue // not an event, or a message that is plain text
		}
		for _, p := range parts {
			switch p.Type {
			case "tool_use":
				if slices.ContainsFunc(allowed, func(a string) bool { return p.Name == a || strings.HasPrefix(p.Name, a+"__") }) {
					calls[p.ID] = true
				}
			case "tool_result":
				if calls[p.ToolUseID] && !p.IsError {
					return true
				}
			}
		}
	}
	return false
}

// connectorMissing is the unavailable error, with the way to fix it.
func connectorMissing(allowed []string) error {
	var servers []string
	for _, a := range allowed {
		server, _, _ := strings.Cut(strings.TrimPrefix(a, "mcp__"), "__")
		if s := "mcp__" + server; !slices.Contains(servers, s) {
			servers = append(servers, s)
		}
	}
	return fmt.Errorf("%w: the account connector (%s) returned nothing, so the answer does not come from it; check that it is connected with `bashy claude mcp list`, have the owner connect it in the vendor's account settings if it is not, then run the command again", ErrUnavailable, strings.Join(servers, ", "))
}
