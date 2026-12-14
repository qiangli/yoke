package resources

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
)

type circleGateway struct {
	transport                              http.RoundTripper
	capability, key, token, origin, branch string
}

func (g *circleGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), "/"+g.capability)
	if !ok || r.URL.IsAbs() {
		http.Error(w, "refused", 403)
		return
	}
	var dest, kind string
	switch {
	case r.Method == "POST" && path == "/v1/responses" && r.URL.RawQuery == "":
		dest = "https://api.openai.com/v1/responses"
		kind = "application/json"
	case r.Method == "GET" && path == "/repo/info/refs" && r.URL.RawQuery == "service=git-receive-pack":
		dest = g.origin + "/info/refs?service=git-receive-pack"
	case r.Method == "POST" && path == "/repo/git-receive-pack" && r.URL.RawQuery == "":
		if !g.createBranch(r) {
			http.Error(w, "only the assigned new branch may be pushed", 403)
			return
		}
		dest = g.origin + "/git-receive-pack"
		kind = "application/x-git-receive-pack-request"
	default:
		http.Error(w, "refused", 403)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, dest, r.Body)
	if err != nil {
		http.Error(w, "invalid upstream", 502)
		return
	}
	req.ContentLength = r.ContentLength
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	if kind == "application/json" {
		req.Header.Set("Authorization", "Bearer "+g.key)
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.SetBasicAuth("x-access-token", g.token)
	}
	resp, err := g.transport.RoundTrip(req)
	if err != nil {
		http.Error(w, "upstream unavailable", 502)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// Accept exactly one receive-pack command followed by a flush. The pack
// itself streams through unchanged. Never permit a delete or force update.
func (g *circleGateway) createBranch(r *http.Request) bool {
	var hdr [4]byte
	if _, err := io.ReadFull(r.Body, hdr[:]); err != nil {
		return false
	}
	n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
	if err != nil || n < 5 || n > 4096 {
		return false
	}
	packet := make([]byte, n+4)
	copy(packet, hdr[:])
	if _, err = io.ReadFull(r.Body, packet[4:]); err != nil || string(packet[n:]) != "0000" {
		return false
	}
	command, _, _ := strings.Cut(string(packet[4:n]), "\x00")
	fields := strings.Split(command, " ")
	zero := strings.Repeat("0", 40)
	if len(fields) != 3 || fields[0] != zero || len(fields[1]) != 40 || fields[1] == zero || g.branch == "" || fields[2] != "refs/heads/"+g.branch {
		return false
	}
	if _, err := hex.DecodeString(fields[1]); err != nil {
		return false
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(packet), r.Body))
	return true
}
