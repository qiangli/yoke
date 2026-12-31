package secrets

import (
	"strings"
	"testing"
)

// One table for the spellings of a value: what a reader can put together
// again must be masked, and ordinary text must come out byte for byte.
// All values are made up.
func TestSpellingsOfAValue(t *testing.T) {
	_, lines := testKey(t)
	header, body, footer := lines[0], lines[1:len(lines)-1], lines[len(lines)-1]
	const (
		tail  = "Zq7mXw2LpN9vKc4RtY8bHs3D" // the part of a made-up value a reader would look for
		value = "hT5" + tail
		hexid = "0f1e2d3c4b5a69788796a5b4c3d2e1f001234567" // a commit id
	)
	sk := "sk-" + tail
	gh := "ghp_" + strings.Repeat("aB3dE5", 5) + "Qw9xLm"
	ghTail := gh[len(gh)-12:]
	known := NewRedactor()
	_ = known.SetShapeMode(ShapeMask)
	if err := known.Register("known", "made/up+value-of-the-machine"); err != nil {
		t.Fatal(err)
	}

	masked := []struct{ id, name, text string }{
		{"F1a", "string opener, then a key", "x=\"\x1b]\"; " + sk + "\n"},
		{"F1a", "C1 string opener inside a token", "ghp_\u009d" + gh[4:] + "\n"},
		{"F1a", "string opener, token divided by a C1 colour code", "+\x1b] ghp_\u009b31;1m" + gh[4:] + "\n"},
		{"F1a", "sequence opener that takes the first letter", "\u009b" + sk + "\n"},
		{"F1a", "sequence opener in quotes, then a key", "x=\"\x1b[\" " + sk + "\n"},
		{"F1a", "string that ends in the middle of a token", "ghp_" + gh[4:10] + "\x1b]0;t\x07" + gh[10:] + "\n"},
		{"F1c", "key header and body in one JSON line, \\u000a", `{"k":"` + header + `\u000a` + strings.Join(body, `\u000a`) + `\u000a` + footer + `"}` + "\n"},
		{"F1c", "encrypted key in one JSON line", `{"k":"` + header + `\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF0123456789ABCDEF\n\n` + strings.Join(body, `\n`) + `\n` + footer + `"}` + "\n"},
		{"F1c", "dash of the prefix as \\u002d", `{"k":"sk\u002d` + tail + `"}` + "\n"},
		{"F1c", "quotes with a backslash", `{\"token\":\"` + value + `\"}` + "\n"},
		{"F1c", "name and value in \\u escapes", `token\u003d\u0022` + value + `\u0022` + "\n"},
		{"F1d", "separator as %3D", "token%3D" + value + "\n"},
		{"F1d", "dash of the prefix as %2D", "key=sk%2D" + tail + "\n"},
		{"F1d", "separator escaped twice", "token%253D" + value + "\n"},
		{"F1e", "value on the next line", "token:\n  " + value + "\n"},
		{"F1e", "value on the next line, folded scalar", "password: >-\n    " + value + "\n"},
		{"F1e", "bearer value on the next line", "Authorization: Bearer\n\t" + value + "\n"},
		{"Q1", "string opener, then a JSON escape in the prefix", "x=\"\x1b]\"; " + `{"k":"sk\u002d` + tail + `"}` + "\n"},
		{"Q1", "string opener, then a separator as %3D", "x=\"\x1b]\"; token%3D" + value + "\n"},
		{"Q1", "C1 string opener, then quotes with a backslash", "x=\u009d; " + `{\"token\":\"` + value + `\"}` + "\n"},
		{"Q1", "string opener, then a key in one JSON line", "x=\x1b] " + `{"k":"` + header + `\u000a` + strings.Join(body, `\u000a`) + `\u000a` + footer + `"}` + "\n"},
		{"Q1", "string opener, escaped dash, C1 colour code in the key", "+\x1b] " + `sk\u002d` + "\u009b31;1m" + tail + "\n"},
		{"Q4", "value on the next line, a comma after it", "{\n  \"token\":\n    \"" + value + "\",\n  \"n\": 1\n}\n"},
		{"Q4", "value on the next line, a comment after it", "token:\n  " + value + "  # rotated in May\n"},
	}
	for _, c := range masked {
		out := maskShapes(t, c.text)
		probe := tail
		switch {
		case strings.Contains(c.text, gh[4:10]):
			probe = ghTail
		case strings.Contains(c.text, body[3]):
			probe = body[3]
		}
		if strings.Contains(out, probe) || strings.Contains(c.text, body[3]) && leakedJSON(out, body) {
			t.Errorf("%s SHOWN: %s", c.id, c.name)
		}
	}

	// A value of the machine in another spelling.
	for _, text := range []string{
		"v=made%2Fup%2Bvalue-of-the-machine\n",
		`{"v":"made\/up\u002bvalue-of-the-machine"}` + "\n",
		"made/up\x1b]+value-of-the-machine\n",
		"x=\"\x1b]\"; v=made%2Fup%2Bvalue-of-the-machine\n",
		"x=\u009d; " + `{"v":"made\/up\u002bvalue-of-the-machine"}` + "\n",
	} {
		if out := string(known.Redact([]byte(text))); strings.Contains(out, "value-of-the-machine") {
			t.Errorf("F1f SHOWN: a known value written as %q", text[:12])
		}
	}

	same := []struct{ id, text string }{
		{"F2", "secret_commit=" + hexid + "\n"},
		{"F2", "secret_file=/srv/app/pkg/secrets/redact.go\n"},
		{"F2", "team-sk-0123456789abcdef\n"},
		{"F2", "secret_name=plan-desk-0123456789abcdef\n"},
		{"F2", "docs/sk-2026-12-30-release-notes.md\n"},
		{"F2", "secret_dir: /var/lib/app/secrets/current/v2\n"},
		{"F2", "token_path=/run/secrets/app/session_token\n"},
		{"F2", "client_secret_rev = " + hexid + "\n"},
		{"M3", "token_name=plan-desk-0123456789abcdef\n"},
		{"M3", "content_hash=" + hexid + "\n"},
		{"M3", "file_hash: sha256:" + hexid + hexid[:24] + "\n"},
		{"M3", "password_file=./conf/app/credentials/primary.txt\n"},
		{"M3", "secret_dir=~/.config/app/secrets/current\n"},
		{"M3", "token_file: /run/user/1000/app/session\n"},
		{"M3", "token_bucket_capacity = defaultBucketCapacity\n"},
		{"M3", "password_reset_template=emails/password_reset_v2.html\n"},
		{"F2", "\"password_file\": \"/etc/app/credentials/primary.txt\",\n"},
		{"F2", "secret_path:\n  /var/lib/app/secrets/current/v2\n"},
		{"plain", `{"msg":"line one\nline two","path":"C:\\new\\table","q":"a \"word\" here"}` + "\n"},
		{"plain", "https://example.test/a%20b?q=x%3Dy&next=%2Fhome%2Findex.html\n"},
		{"plain", "\x1b[32m+\tclient_token := lookup(ctx, request.Account)\x1b[m\n"},
		{"plain", "progress\r 50%\r100%\x1b[K\n\x1b]0;title\x07done\n"},
		{"plain", "token:\n  see the vault\nsecret:\n  - one\n  - two\n"},
		{"plain", "the key: 100%25 of it, 3%2C4 and \\u00e9t\\u00e9\n"},
	}
	for _, c := range same {
		if out := maskShapes(t, c.text); out != c.text {
			t.Errorf("%s CHANGED: %q came out as %q", c.id, c.text, out)
		}
	}

	// The other side of each rule that lets a name through.
	for name, text := range map[string]string{
		"a key after a name with a dash, capitals in it":   "team-" + sk + "\n",
		"a key as the last part of an address":             "https://example.test/v1/" + sk + "\n",
		"a token named as such, forty hex digits":          "token=" + hexid + "\n",
		"a value that only starts like a folder":           "secret=/" + value + "+" + value + "\n",
		"a name that ends in _name, but with a key in it":  "secret_name=" + sk + "\n",
		"M3 the hash of a password":                        "password_hash=" + hexid + "\n",
		"M3 the hash of a token":                           "token_hash: \"" + hexid + "\"\n",
		"M3 the hash of a key, name in quotes":             "\"api_key_hash\": \"" + hexid + "\",\n",
		"M3 encoded bytes that start like a folder":        "api_secret=/aB3/" + value + "\n",
		"M3 a path under a name that says token":           "token: /run/user/1000/app/" + value + "\n",
		"M3 a name that ends in _file, the value no path":  "password_file=" + value + "\n",
		"M3 a name that ends in _path, value on next line": "token_path:\n  " + value + "\n",
	} {
		probe := tail
		if strings.Contains(text, hexid) {
			probe = hexid
		}
		if out := maskShapes(t, text); strings.Contains(out, probe) {
			t.Errorf("F2 SHOWN: %s", name)
		}
	}
}

// leakedJSON reports a line of a key body readable in a one-line JSON text.
func leakedJSON(out string, body []string) bool {
	for _, line := range body {
		if len(line) >= 16 && strings.Contains(out, line) {
			return true
		}
	}
	return false
}

// A writer that gets the text in pieces masks the same spellings.
func TestSpellingsOfAValueInAStream(t *testing.T) {
	const tail = "Zq7mXw2LpN9vKc4RtY8bHs3D"
	for _, text := range []string{
		"first line\ntoken%3DhT5" + tail + "\nlast line\n",
		`first line` + "\n" + `{"k":"sk\u002d` + tail + `"}` + "\nlast line\n",
		"first line\ntoken:\n  hT5" + tail + "\nlast line\n",
		"first line\nx=\"\x1b]\"; sk-" + tail + "\nlast line\n",
		"first line\nx=\"\x1b]\"; token%3DhT5" + tail + "\nlast line\n",
		"first line\npassword_hash=0f1e2d3c4b5a6978" + tail + "\nlast line\n",
	} {
		for size := 1; size <= len(text); size++ {
			var out strings.Builder
			w := shapeMasker(false).Writer(&out)
			for i := 0; i < len(text); i += size {
				if _, err := w.Write([]byte(text[i:min(i+size, len(text))])); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); strings.Contains(got, tail) || !strings.HasPrefix(got, "first line\n") || !strings.HasSuffix(got, "\nlast line\n") {
				t.Errorf("writes of %d: %q came out as %q", size, text[:24], got)
				break
			}
		}
	}
}
