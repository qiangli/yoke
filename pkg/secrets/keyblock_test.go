package secrets

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"
)

// maskShapes masks as a caller does that does not say where its text goes:
// with the rule for key material that has no header, as for a reader away
// from the machine. maskLocal masks as a place at the machine that says so.
func maskShapes(t *testing.T, text string) string {
	t.Helper()
	return string(shapeMasker(false).Redact([]byte(text)))
}

func maskLocal(t *testing.T, text string) string {
	t.Helper()
	return string(shapeMasker(true).Redact([]byte(text)))
}

// shapeMasker with local false says nothing: SetLocal is not called at all.
func shapeMasker(local bool) *Redactor {
	r := NewRedactor()
	_ = r.SetShapeMode(ShapeMask)
	if local {
		r.SetLocal(true)
	}
	return r
}

func testKey(t *testing.T) (*rsa.PrivateKey, []string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	text := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return key, strings.Split(strings.TrimSpace(text), "\n")
}

func marked(mark string, lines []string) string {
	return mark + strings.Join(lines, "\n"+mark) + "\n"
}

// leaked reports a line of the key body that can still be read in out.
func leaked(out string, lines []string) string {
	for _, line := range lines[1 : len(lines)-1] {
		if len(line) >= 16 && strings.Contains(strings.NewReplacer("\x1b[0m", "", "\r", "").Replace(out), line) {
			return line[:8] + "…"
		}
	}
	return ""
}

func TestKeyBodyIsMasked(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	_, lines := testKey(t)
	body := lines[1 : len(lines)-1]
	block := strings.Join(lines, "\n") + "\n"
	random := make([]byte, 400)
	rand.Read(random)
	openssh := string(pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: random}))
	encrypted := lines[0] + "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0123456789ABCDEF0123456789ABCDEF\n\n" + strings.Join(lines[1:], "\n") + "\n"
	for _, c := range []struct {
		name, text, keep string
		probe            []string
	}{
		{"plain file", "before\n" + block + "after\n", "before\n[redacted:private-key]\n-----END RSA PRIVATE KEY-----\nafter\n", lines},
		{"added in a patch", "+++ b/k\n@@ -0,0 +1,27 @@\n" + marked("+", lines) + " next\n", "+[redacted:private-key]\n+-----END RSA PRIVATE KEY-----\n next\n", lines},
		{"removed in a patch", marked("-", lines), "-[redacted:private-key]\n------END RSA PRIVATE KEY-----\n", lines},
		{"indented by four", marked("    ", lines), "    [redacted:private-key]\n", lines},
		{"carriage returns", strings.ReplaceAll(block, "\n", "\r\n"), "[redacted:private-key]\r\n-----END", lines},
		{"one line of JSON", `{"private_key": "` + strings.Join(lines, `\n`) + `\n", "id": 7}` + "\n", `"[redacted:private-key]-----END RSA PRIVATE KEY-----\n", "id": 7}`, lines},
		{"encrypted, with fields", encrypted, "[redacted:private-key]\n-----END", lines},
		{"OpenSSH", openssh, "[redacted:private-key]\n-----END OPENSSH PRIVATE KEY-----\n", strings.Split(strings.TrimSpace(openssh), "\n")},
		{"cut after the header", strings.Join(lines[:9], "\n"), "[redacted:private-key]", lines},
		{"cut in a line", marked("+", lines[:9]) + "+" + lines[9][:21], "+[redacted:private-key]", lines},
		{"middle as context", "@@ -8,5 +8,5 @@\n" + marked(" ", body[6:11]) + "-old\n", "@@ -8,5 +8,5 @@\n [redacted:key-or-encoded-block]\n-old\n", lines},
		{"two lines", "x\n" + body[3] + "\n" + body[4] + "\ny\n", "x\n[redacted:key-or-encoded-block]\ny\n", lines},
		{"end without header", marked("+", lines[len(lines)-4:]), "+[redacted:key-or-encoded-block]\n+-----END RSA PRIVATE KEY-----\n", lines},
		{"colour in every line", marked("\x1b[32m+", lines) + "\x1b[0m", "[redacted:private-key]", lines},
	} {
		out := maskShapes(t, c.text)
		if line := leaked(out, c.probe); line != "" {
			t.Errorf("%s: key line %s is shown", c.name, line)
		}
		if !strings.Contains(out, c.keep) {
			t.Errorf("%s: want %q in\n%s", c.name, c.keep, out)
		}
		// A key under its header is masked the same at the machine; lines
		// without a header are left as they are there.
		local := maskLocal(t, c.text)
		if strings.Contains(c.keep, "key-or-encoded-block") {
			if local != c.text {
				t.Errorf("%s, at the machine: changed\n%s", c.name, local)
			}
		} else if local != out {
			t.Errorf("%s, at the machine: want the same as from away, got\n%s", c.name, local)
		}
	}
}

// Fixed blocks built from short pieces so no key text sits in the repo:
// a two-line block with seven slashes in 128 bytes, and blocks whose first
// base64 line starts with '+' in plain, context, indented, and diff forms.
func TestKeyBlockSlashesAndLeadingPlus(t *testing.T) {
	slash1 := strings.Repeat("Ab3/", 4) + strings.Repeat("Cd4eFg5h", 6)
	slash2 := strings.Repeat("Jk6/", 3) + strings.Repeat("Lm7nPq8r", 6) + "St9u"
	plus1 := "+" + strings.Repeat("aB3dE5fG", 7) + "hI7jK9l"
	plus2 := strings.Repeat("mN2pQ4rS", 8)
	plusBoth2 := "+" + strings.Repeat("mN2pQ4rS", 7) + "tU6vW8x"
	plusOnly1 := "+" + strings.Repeat("aBcDeFgH", 7) + "iJkLmNo"
	plusOnly2 := strings.Repeat("pQrStUvW", 8)

	for _, c := range []struct{ name, text, want string }{
		{
			"two lines with seven slashes",
			"x\n" + slash1 + "\n" + slash2 + "\ny\n",
			"x\n[redacted:key-or-encoded-block]\ny\n",
		},
		{
			"two lines, first starts with plus",
			"x\n" + plus1 + "\n" + plus2 + "\ny\n",
			"x\n[redacted:key-or-encoded-block]\ny\n",
		},
		{
			"two lines, both start with plus (residual keeps leading plus)",
			"x\n" + plus1 + "\n" + plusBoth2 + "\ny\n",
			"x\n+[redacted:key-or-encoded-block]\ny\n",
		},
		{
			"two lines, leading plus is the only mixed char",
			"x\n" + plusOnly1 + "\n" + plusOnly2 + "\ny\n",
			"x\n[redacted:key-or-encoded-block]\ny\n",
		},
		{
			"middle as context, first starts with plus",
			"@@ -8,5 +8,5 @@\n" + marked(" ", []string{plus1, plus2}) + "-old\n",
			"@@ -8,5 +8,5 @@\n [redacted:key-or-encoded-block]\n-old\n",
		},
		{
			"end without header, first starts with plus",
			marked("+", []string{plus1, plus2, "-----END RSA PRIVATE KEY-----"}),
			"+[redacted:key-or-encoded-block]\n+-----END RSA PRIVATE KEY-----\n",
		},
		{
			"removed in a patch, first starts with plus",
			marked("-", []string{plus1, plus2}),
			"-[redacted:key-or-encoded-block]\n",
		},
		{
			"indented, first starts with plus",
			marked("    ", []string{plus1, plus2}),
			"    [redacted:key-or-encoded-block]\n",
		},
		{
			"added in a patch keeps diff mark",
			marked("+", []string{plus2, slash1}),
			"+[redacted:key-or-encoded-block]\n",
		},
		{
			"added then context keeps diff mark",
			"+" + plus2 + "\n " + slash1 + "\n",
			"+[redacted:key-or-encoded-block]\n",
		},
	} {
		if got := maskShapes(t, c.text); got != c.want {
			t.Errorf("%s:\ngot:  %q\nwant: %q", c.name, got, c.want)
		}
		if local := maskLocal(t, c.text); local != c.text {
			t.Errorf("%s, at the machine: changed\n%s", c.name, local)
		}
	}
}

// What is common in a repository and is not a key.
func TestKeyBlockFalseAlarms(t *testing.T) {
	key, lines := testKey(t)
	sum := func(i int) []byte { s := sha256.Sum256([]byte{byte(i)}); return s[:] }
	var gosum, lock, hexes, digests, paths strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&gosum, "example.org/mod%d v1.%d.0 h1:%s\nexample.org/mod%d v1.%d.0/go.mod h1:%s\n", i, i, base64.StdEncoding.EncodeToString(sum(i)), i, i, base64.StdEncoding.EncodeToString(sum(i+100)))
		wide := append(sum(i), sum(i+50)...)
		fmt.Fprintf(&lock, "    \"node_modules/pkg%d\": {\n      \"version\": \"1.0.%d\",\n      \"resolved\": \"https://registry.example.org/pkg%d/-/pkg%d-1.0.%d.tgz\",\n      \"integrity\": \"sha512-%s\"\n    },\n", i, i, i, i, i, base64.StdEncoding.EncodeToString(wide))
		fmt.Fprintf(&hexes, "%s\n", hex.EncodeToString(sum(i)))
		fmt.Fprintf(&digests, "%s\n", base64.StdEncoding.EncodeToString(sum(i)))
		fmt.Fprintf(&paths, "src/components/Dashboard/WidgetContainer/Panel%d/index\n", i)
	}
	yarn := "pkg@^1.0.0:\n  version \"1.0.0\"\n  integrity sha512-" + base64.StdEncoding.EncodeToString(append(sum(1), sum(2)...)) + "\n"
	authorized := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + base64.RawStdEncoding.EncodeToString(sum(9)) + " somebody@example\n"
	for name, text := range map[string]string{
		"go.sum": gosum.String(), "package lock": lock.String(), "yarn lock": yarn, "hex hash list": hexes.String(),
		"upper hex list": strings.ToUpper(hexes.String()), "digest list": digests.String(), "public key line": authorized,
		"folder list": paths.String(),
		"prose":       "The header -----BEGIN RSA PRIVATE KEY----- opens a key. The rest of this sentence stays.\n",
		"code":        "if strings.HasPrefix(s, \"-----BEGIN PRIVATE KEY-----\") {\n\treturn parse(s)\n}\n",
	} {
		out := maskShapes(t, text)
		want := strings.NewReplacer("-----BEGIN RSA PRIVATE KEY-----", "[redacted:private-key]", "-----BEGIN PRIVATE KEY-----", "[redacted:private-key]").Replace(text)
		if out != want {
			t.Errorf("%s was changed:\n%s", name, out)
		}
	}

	// Masked, and said to be what it may be: nobody reads these by eye.
	picture := make([]byte, 3000)
	rand.Read(picture)
	encoded := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), picture...))
	var wrapped strings.Builder
	for i := 0; i < len(encoded); i += 76 {
		wrapped.WriteString(encoded[i:min(i+76, len(encoded))] + "\n")
	}
	image := "image:\n" + wrapped.String() + "end\n"
	if out := maskShapes(t, image); out != "image:\n[redacted:key-or-encoded-block]\nend\n" {
		t.Errorf("picture in base64:\n%s", out)
	}
	if out := maskLocal(t, image); out != image {
		t.Errorf("picture in base64, at the machine:\n%s", out)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if out := maskShapes(t, cert); out != "-----BEGIN CERTIFICATE-----\n[redacted:key-or-encoded-block]\n-----END CERTIFICATE-----\n" {
		t.Errorf("certificate:\n%s", out)
	}
	if out := maskLocal(t, cert); out != cert {
		t.Errorf("certificate, at the machine:\n%s", out)
	}
	// A log at the machine says so itself and keeps both.
	var shell, records bytes.Buffer
	w := NewHostRedactingWriter(&shell)
	w.Write([]byte(cert + image))
	w.Close()
	NewHostRecordWriter(&records).Write([]byte(cert + image))
	if shell.String() != cert+image || records.String() != cert+image {
		t.Errorf("certificate and picture in a log at the machine:\n%s\n%s", shell.String(), records.String())
	}
	if found := DetectLocalCredentialShapes([]byte(cert + image)); len(found) != 0 {
		t.Errorf("certificate and picture reported at the machine as %d credential shapes", len(found))
	}
	// A caller that does not say which side it is on gets the stricter rule.
	for name, out := range map[string]string{
		"NewRedactor":       maskShapes(t, cert),
		"EnvValueRedactor":  string(EnvValueRedactor(nil).Redact([]byte(cert))),
		"RedactKnownValues": RedactKnownValues(cert),
	} {
		if out != "-----BEGIN CERTIFICATE-----\n[redacted:key-or-encoded-block]\n-----END CERTIFICATE-----\n" {
			t.Errorf("%s, side not said:\n%s", name, out)
		}
	}
	if found := DetectCredentialShapes([]byte(cert + image)); len(found) != 2 || found[0].Kind != "key-or-encoded-block" {
		t.Errorf("certificate and picture, side not said: %d credential shapes", len(found))
	}
	_ = lines
}

func TestCredentialSeenThroughControlText(t *testing.T) {
	token := "ghp_" + strings.Repeat("aB3dE5", 6)
	r := NewRedactor()
	_ = r.SetShapeMode(ShapeMask)
	if err := r.Register("known", "correct-horse-battery"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ text, want string }{
		{"a ghp_\x1b[0m" + token[4:] + " b", "a [redacted:github-token] b"},
		{"\x1b[1mghp_" + token[4:20] + "\x1b]8;;http://x\x07" + token[20:] + "\x1b[0m\n", "\x1b[1m[redacted:github-token]\x1b[0m\n"},
		{"gh\u009b31mp_" + token[4:] + "\n", "[redacted:github-token]\n"},
		{"token\x1b[0m=\x08wJalrXUtnFEMI/K7MDENG+bPxRfiCY\r\n", "token\x1b[0m=\x08[redacted:credential]\r\n"},
		{"correct-\x1b[31mhorse\x00-battery!", "[redacted:known]!"},
		{"plain \x1b[31mred\x1b[0m text\r\n", "plain \x1b[31mred\x1b[0m text\r\n"},
	} {
		if got := string(r.Redact([]byte(c.text))); got != c.want {
			t.Errorf("Redact(%q) = %q, want %q", c.text, got, c.want)
		}
	}
	for text, want := range map[string]string{
		"a\x1b[1;31mb\x1b[0mc\td\n": "abc\td\n",
		"\x1b]0;title\x07x\x1b(By":  "xy",
		"a\rb\x00c\x7fd\u0085e":     "abcde",
		"open \x1b]8;;u\nnext":      "open \nnext",
		"end\x1b":                   "end",
		"ünïcode stays":             "ünïcode stays",
	} {
		if got := StripControl(text); got != want {
			t.Errorf("StripControl(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestSecretInTheMiddleOfAName(t *testing.T) {
	value := strings.Repeat("wJalrXUtnF", 4)
	for _, name := range []string{"aws_secret_access_key", "AWS_SECRET_ACCESS_KEY", "SecretAccessKey", "secretKey", "client_secret_v2", "app.secret-value", "secret"} {
		for _, form := range []string{"%s = %s\n", "%s=%s\n", "\"%s\": \"%s\",\n", "+%s: %s\n"} {
			text := fmt.Sprintf(form, name, value)
			if out := maskShapes(t, text); strings.Contains(out, value) || !strings.Contains(out, name) {
				t.Errorf("%q came out as %q", text, out)
			}
		}
	}
	for _, text := range []string{
		"secretary=" + value + "\n", "secretariat: " + value + "\n", "secrets_are_bad " + value + "\n",
		"the secret of success = work\n", "secret_access_key=short\n",
	} {
		if out := maskShapes(t, text); out != text {
			t.Errorf("%q came out as %q", text, out)
		}
	}
}

// A writer gets a key in pieces; no piece of it may come out.
func TestKeyInAStreamIsMasked(t *testing.T) {
	_, lines := testKey(t)
	for name, text := range map[string]string{
		"file":    "first line\n" + strings.Join(lines, "\n") + "\nlast line\n",
		"patch":   "@@ -1,2 +1,29 @@\n context\n" + marked("+", lines) + " more\n",
		"context": strings.Repeat("some text before the lines\n", 12) + marked(" ", lines[3:12]) + "-gone\n",
		"returns": "first line\r\n" + strings.Join(lines, "\r\n") + "\r\nlast line\r\n",
		"colour":  "first line\n" + marked("\x1b[32m+", lines) + "\x1b[0m last line\n",
	} {
		sizes := []int{1, 7, 64, 65, 66, 100, 255, 256, 300, 1000, 4096}
		for split := 1; split <= len(text); split += 13 {
			sizes = append(sizes, -split)
		}
		for _, size := range sizes {
			for _, local := range []bool{false, true} {
				if name == "context" && local {
					continue // no header: left as it is at the machine
				}
				r := shapeMasker(local)
				var out bytes.Buffer
				w := r.Writer(&out)
				if size < 0 { // two writes, divided at -size
					w.Write([]byte(text[:-size]))
					w.Write([]byte(text[-size:]))
				} else {
					for rest := text; rest != ""; {
						n := min(size, len(rest))
						w.Write([]byte(rest[:n]))
						rest = rest[n:]
					}
				}
				w.Close()
				got := out.String()
				if line := leaked(got, lines); line != "" {
					t.Fatalf("%s in writes of %d: key line %s is shown\n%s", name, size, line, got)
				}
				first, last := text[:strings.Index(text, "\n")+1], text[strings.LastIndex(text[:len(text)-1], "\n")+1:]
				if !strings.HasPrefix(got, first) || !strings.HasSuffix(got, last) {
					t.Fatalf("%s in writes of %d: the text around the key is lost\n%s", name, size, got)
				}
			}
		}
	}
}

func TestMaskingFiveMegabytes(t *testing.T) {
	_, lines := testKey(t)
	random := make([]byte, 1<<20)
	rand.Read(random)
	encoded := base64.StdEncoding.EncodeToString(random)
	var b strings.Builder
	for i := 0; b.Len() < 5<<20; i++ {
		switch i % 4 {
		case 0: // source text
			b.WriteString(strings.Repeat("func value(i int) (string, error) { return name[i], nil } // ordinary line\n", 3000))
		case 1: // a patch with colour
			b.WriteString(strings.Repeat("\x1b[32m+\tclient_token := lookup(ctx, request.Account)\x1b[m\n", 3000))
		case 2: // a wrapped binary file
			for j := 0; j+76 <= 400000; j += 76 {
				b.WriteString(encoded[j:j+76] + "\n")
			}
		case 3:
			b.WriteString(strings.Join(lines, "\r\n") + "\r\n")
		}
	}
	text := b.String()
	r := shapeMasker(false)
	best := time.Hour
	var out []byte
	for range 3 {
		start := time.Now()
		out = r.Redact([]byte(text))
		best = min(best, time.Since(start))
	}
	t.Logf("%d bytes masked in %v", len(text), best)
	if line := leaked(string(out), lines); line != "" {
		t.Errorf("key line %s is shown", line)
	}
	if !testing.Short() && best > time.Second {
		t.Errorf("masking %d bytes took %v", len(text), best)
	}
}

func TestKeyPrefixInIdentifier(t *testing.T) {
	const key = "sk-0123456789abcdef"
	for _, name := range []string{
		"task-12345678-1234-1234-1234-123456789abc", "desk-0123456789abcdef",
		"plan-desk-0123456789abcdef", "docs/risk-register-for-the-release.md",
		"disk-usage-report-2026-12-30", "ask-supervisor-not-user-first", "1" + key,
	} {
		if got := RedactKnownValues(name); got != name {
			t.Errorf("identifier changed to %q", got)
		}
	}
	for _, prefix := range []string{
		"", " ", "KEY_", "x-", "token=", `\n`, `\r`, `\t`, `\b`, `\f`,
		`\u003d`, `\uAB12`, "%3D", "%af", "%20",
	} {
		if strings.Contains(RedactKnownValues(prefix+key), key) {
			t.Errorf("key still visible after %q", prefix)
		}
	}
}
