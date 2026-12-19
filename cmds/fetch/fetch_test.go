package fetchcmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/cmds/fetch/agentwire"
	"github.com/qiangli/yoke/pkg/webbotauth"
)

func runFetch(t *testing.T, stdin string, args ...string) (out, errOut string, code int) {
	t.Helper()
	var o, e bytes.Buffer
	rc := &tool.RunContext{
		Ctx:   context.Background(),
		Stdio: tool.Stdio{In: strings.NewReader(stdin), Out: &o, Err: &e},
	}
	code = cmd.Run(rc, args)
	return o.String(), e.String(), code
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/text", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "hello world")
	})
	mux.HandleFunc("/html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<h1>Title</h1><p>Some <b>bold</b> text.</p>")
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Seen-Method", r.Method)
		w.Header().Set("X-Seen-Auth", r.Header.Get("Authorization"))
		w.Header().Set("X-Seen-Custom", r.Header.Get("X-Custom"))
		io.WriteString(w, string(body))
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestFetchGetText(t *testing.T) {
	s := testServer(t)
	out, _, code := runFetch(t, "", s.URL+"/text")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out) != "hello world" {
		t.Errorf("body = %q, want hello world", out)
	}
}

func TestFetchJSONEnvelope(t *testing.T) {
	s := testServer(t)
	out, _, code := runFetch(t, "", "--json", s.URL+"/text")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("not JSON: %v (%q)", err, out)
	}
	if env["schema_version"] != fetchSchemaVersion {
		t.Errorf("schema = %v", env["schema_version"])
	}
	if env["status_code"].(float64) != 200 || env["body"] != "hello world" {
		t.Errorf("envelope = %+v", env)
	}
}

func TestFetchHeadersAuthAndPost(t *testing.T) {
	s := testServer(t)
	// -d implies POST; -H and -t set request headers the echo server reflects.
	out, _, code := runFetch(t, "", "--json", "-H", "X-Custom: abc", "-t", "tok123",
		"-d", "payload", s.URL+"/echo")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var env map[string]any
	json.Unmarshal([]byte(out), &env)
	if env["body"] != "payload" {
		t.Errorf("echoed body = %v, want payload", env["body"])
	}
	hdr := env["headers"].(map[string]any)
	if hdr["X-Seen-Method"] != "POST" {
		t.Errorf("method = %v, want POST (implied by -d)", hdr["X-Seen-Method"])
	}
	if hdr["X-Seen-Custom"] != "abc" {
		t.Errorf("custom header not sent: %v", hdr["X-Seen-Custom"])
	}
	if hdr["X-Seen-Auth"] != "Bearer tok123" {
		t.Errorf("bearer token not sent: %v", hdr["X-Seen-Auth"])
	}
}

func TestFetchMarkdown(t *testing.T) {
	s := testServer(t)
	out, _, code := runFetch(t, "", "--md", s.URL+"/html")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	// h2m renders <h1> as "# Title" and <b> as **bold**.
	if !strings.Contains(out, "# Title") || !strings.Contains(out, "**bold**") {
		t.Errorf("markdown conversion failed:\n%s", out)
	}
}

func TestFetchFailFlag(t *testing.T) {
	s := testServer(t)
	// Without -f, a 404 is still exit 0 (body delivered).
	if _, _, code := runFetch(t, "", s.URL+"/missing"); code != 0 {
		t.Errorf("404 without -f should be exit 0, got %d", code)
	}
	// With -f, status >= 400 exits non-zero.
	if _, _, code := runFetch(t, "", "-f", s.URL+"/missing"); code == 0 {
		t.Error("-f on 404 should exit non-zero")
	}
}

func TestFetchDataFromStdin(t *testing.T) {
	s := testServer(t)
	out, _, _ := runFetch(t, "from-stdin", "--json", "-d", "@-", s.URL+"/echo")
	var env map[string]any
	json.Unmarshal([]byte(out), &env)
	if env["body"] != "from-stdin" {
		t.Errorf("stdin body = %v, want from-stdin", env["body"])
	}
}

func TestFetchAgentChannels(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Bashy-Shaped", `module="docs, west", revision="e1", agents="/agents.txt"`)
		w.Header().Add("Link", `</a,b.md>; rel="alternate"; type="text/markdown", </mcp>; rel="service-desc help"`)
		w.Header().Add("Link", `</llms.txt>; rel=describedby`)
		switch r.URL.Path {
		case "/html":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<h1>Title</h1><section id="agents"><h2>For agents</h2><p>Agent instructions</p></section>`)
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"title":"Title","agents":{"instructions":"Agent instructions"}}`)
		default:
			w.Header().Set("Content-Type", "text/markdown")
			io.WriteString(w, "---\nagent:\n  instructions: fallback\n---\n## For agents {#agents}\n\nAgent instructions\n\n## Title")
		}
	}))
	defer s.Close()
	for _, path := range []string{"/html", "/json", "/markdown"} {
		t.Run(path, func(t *testing.T) {
			out, log, code := runFetch(t, "", "--json=false", s.URL+path)
			if i := strings.Index(out, "Agent instructions"); code != 0 || i < 0 || i > strings.Index(out, "Bashy-Shaped:") || !strings.Contains(out, "Link: </llms.txt>") {
				t.Fatalf("text: %q %q %d", out, log, code)
			}
			out, log, code = runFetch(t, "", "--json", s.URL+path)
			var got struct {
				AgentBlock string                `json:"agent_block"`
				Shaped     map[string]string     `json:"bashy_shaped"`
				Links      []agentwire.AgentLink `json:"links"`
			}
			if code != 0 || json.Unmarshal([]byte(out), &got) != nil || !strings.Contains(got.AgentBlock, "Agent instructions") ||
				got.Shaped["module"] != "docs, west" || len(got.Links) != 3 || got.Links[0].URL != "/a,b.md" || len(got.Links[1].Rel) != 2 {
				t.Fatalf("JSON: %q %q %d", out, log, code)
			}
		})
	}
}

func TestFetchUserAgentAndSign(t *testing.T) {
	var seen http.Header
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		io.WriteString(w, "ok")
	}))
	t.Cleanup(s.Close)
	t.Setenv(webbotauth.EnvSign, "")

	if _, _, code := runFetch(t, "", s.URL); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if ua := seen.Get("User-Agent"); !strings.HasPrefix(ua, "bashy-fetch") {
		t.Fatalf("default User-Agent %q", ua)
	}
	if seen.Get("Signature") != "" || seen.Get("Signature-Input") != "" {
		t.Fatal("unsigned by default, yet signed")
	}
	if runFetch(t, "", "-A", "custom/1", s.URL); seen.Get("User-Agent") != "custom/1" {
		t.Fatalf("--user-agent %q", seen.Get("User-Agent"))
	}
	if runFetch(t, "", "-H", "User-Agent: hdr/2", s.URL); seen.Get("User-Agent") != "hdr/2" {
		t.Fatalf("-H User-Agent %q", seen.Get("User-Agent"))
	}

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, _ := ssh.MarshalPrivateKey(priv, "outpost@test")
	keyPath := filepath.Join(t.TempDir(), "ssh_host_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(webbotauth.EnvKey, keyPath)
	agent := "https://agent.example" + webbotauth.DirectoryPath
	if _, errOut, code := runFetch(t, "", "--sign", "--signature-agent", agent, s.URL); code != 0 {
		t.Fatalf("--sign exit %d: %s", code, errOut)
	}
	kid := webbotauth.Thumbprint(priv.Public().(ed25519.PublicKey))
	if in := seen.Get("Signature-Input"); !strings.Contains(in, `keyid="`+kid+`"`) || !strings.Contains(in, `tag="web-bot-auth"`) || !strings.Contains(in, `"signature-agent"`) {
		t.Fatalf("Signature-Input %q", in)
	}
	if seen.Get("Signature-Agent") != `"`+agent+`"` || !strings.HasPrefix(seen.Get("Signature"), "sig1=:") {
		t.Fatalf("signature headers %v", seen)
	}

	t.Setenv(webbotauth.EnvKey, filepath.Join(t.TempDir(), "absent"))
	if _, errOut, code := runFetch(t, "", "--sign", s.URL); code == 0 || !strings.Contains(errOut, "no outpost identity") {
		t.Fatalf("missing key: exit %d %q", code, errOut)
	}
}

// -o FILE is a download: the bytes on disk are the body, exactly (curl -o).
// A trailing newline used to be added, so a binary's checksum never matched.
func TestFetchOutputFileIsByteExact(t *testing.T) {
	payload := []byte{0x1f, 0x8b, 0x08, 0x00, 0xff, 0x00, 'x', 0x09} // no trailing newline
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(payload)
	}))
	t.Cleanup(s.Close)
	file := filepath.Join(t.TempDir(), "blob.bin")
	if _, errOut, code := runFetch(t, "", "-f", "-o", file, s.URL); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("file = %q, want the body byte-exact %q", got, payload)
	}
}
