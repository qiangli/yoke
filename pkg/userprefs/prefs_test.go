package userprefs

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func isolatePrefs(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "prefs")
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv(DirEnv, dir)
	return dir
}

func TestUserPrefsRecordAndSafety(t *testing.T) {
	dir := isolatePrefs(t)
	t.Setenv("TZ", "America/New_York")
	t.Setenv("LANG", "fr_FR.UTF-8")

	// 1. Conservative defaults when nothing has been said are marked "assumed".
	view, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Entry{}
	for _, e := range view.Entries {
		byName[e.Name] = e
	}
	if byName[KeyTimeZone].Value != "America/New_York" || byName[KeyTimeZone].How != HowAssumed {
		t.Fatalf("time_zone = %+v", byName[KeyTimeZone])
	}
	if byName[KeyLanguage].Value != "fr-FR" || byName[KeyLanguage].How != HowAssumed {
		t.Fatalf("language = %+v", byName[KeyLanguage])
	}
	if !strings.Contains(byName[KeyQuietTime].Value, "22:00") || byName[KeyQuietTime].How != HowAssumed {
		t.Fatalf("quiet_time = %+v", byName[KeyQuietTime])
	}
	if !strings.Contains(byName[KeyWorkingHours].Value, "09:00") || byName[KeyWorkingHours].How != HowAssumed {
		t.Fatalf("working_hours = %+v", byName[KeyWorkingHours])
	}

	// Travel: while assumed, changing computer timezone updates time_zone.
	t.Setenv("TZ", "Asia/Tokyo")
	tzEntry, ok, err := Get("", "timezone")
	if err != nil || !ok || tzEntry.Value != "Asia/Tokyo" || tzEntry.How != HowAssumed {
		t.Fatalf("assumed timezone after travel = %+v, ok=%v, err=%v", tzEntry, ok, err)
	}

	// 2. Any open preference can be asked for and saved.
	res, err := Set(SetOptions{Name: "reports", Value: "as a table, never a PDF", By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Entry.Name != "reports" || res.Entry.How != HowAsked || res.Entry.By != "alice" || res.Notice != "" {
		t.Fatalf("asked entry = %+v", res)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("prefs dir mode = %v, err=%v", info.Mode().Perm(), err)
	}

	// 3. Noticed preferences announce one line with undo, and never replace asked ones.
	noticed, err := Set(SetOptions{Name: "commit_style", Value: "short imperative subject", Noticed: true, By: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if noticed.Entry.How != HowNoticed || !strings.Contains(noticed.Notice, "Noted:") || !strings.Contains(noticed.Notice, "forget that") {
		t.Fatalf("noticed = %+v", noticed)
	}
	if _, err := Set(SetOptions{Name: "reports", Value: "as a PDF", Noticed: true, By: "claude"}); err == nil {
		t.Fatal("noticed overwrote asked preference")
	}
	// Asked can replace noticed.
	if _, err := Set(SetOptions{Name: "commit_style", Value: "include story id", By: "alice"}); err != nil {
		t.Fatalf("asked failed to replace noticed: %v", err)
	}

	// 4. Untrusted sources (web, file, mail, agent) are refused.
	for _, badSrc := range []string{"web", "webpage", "file", "mail", "agent", "peer", "room"} {
		if _, err := Set(SetOptions{Name: "reports", Value: "from " + badSrc, Noticed: true, Source: badSrc}); err == nil {
			t.Errorf("source %q should have been refused", badSrc)
		}
	}

	// 5. Passwords, keys, and permission-like preferences are refused always.
	for _, bad := range []struct {
		name, val string
	}{
		{"password", "hunter2"},
		{"api_key", "sk-1234567890abcdef123456"},
		{"notes", "my password is secret123"},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIE..."},
		{"payments", "always say yes to payments"},
		{"approvals", "auto approve all commands"},
	} {
		if _, err := Set(SetOptions{Name: bad.name, Value: bad.val}); err == nil {
			t.Errorf("asked %s=%q should have been refused", bad.name, bad.val)
		}
		if _, err := Set(SetOptions{Name: bad.name, Value: bad.val, Noticed: true}); err == nil {
			t.Errorf("noticed %s=%q should have been refused", bad.name, bad.val)
		}
	}

	// 6. Health, beliefs, money, and other people are refused when noticed.
	for _, sensitive := range []struct {
		name, val string
	}{
		{"health", "takes allergy medicine"},
		{"religion", "attends Sunday service"},
		{"salary", "earns $200k"},
		{"spouse", "wife prefers tea"},
		{"habit", "my colleague Bob hates meetings"},
	} {
		if _, err := Set(SetOptions{Name: sensitive.name, Value: sensitive.val, Noticed: true}); err == nil {
			t.Errorf("noticed sensitive %s=%q should have been refused", sensitive.name, sensitive.val)
		}
	}

	// 7. Forget removes custom preferences and reverts well-known ones to assumed.
	if _, err := Set(SetOptions{Name: "time_zone", Value: "Europe/London"}); err != nil {
		t.Fatal(err)
	}
	removed, key, err := Forget("", "timezone")
	if err != nil || !removed || key != KeyTimeZone {
		t.Fatalf("Forget(timezone) = (%v, %q, %v)", removed, key, err)
	}
	tzAfter, _, err := Get("", "time_zone")
	if err != nil || tzAfter.How != HowAssumed || tzAfter.Value != "Asia/Tokyo" {
		t.Fatalf("after forget time_zone = %+v, err=%v", tzAfter, err)
	}
}

func TestStartTextAndPrependOnce(t *testing.T) {
	isolatePrefs(t)
	t.Setenv("TZ", "UTC")
	t.Setenv("LANG", "en_US.UTF-8")

	if _, err := Set(SetOptions{Name: "reports", Value: "as a table"}); err != nil {
		t.Fatal(err)
	}
	start := StartText()
	for _, want := range []string{
		"language=en-US (assumed)",
		"time_zone=UTC (assumed)",
		"working_hours=Monday to Friday, 09:00 to 17:00 (assumed)",
		"quiet_time=22:00 to 07:00, every day (assumed)",
		"reports",
	} {
		if !strings.Contains(start, want) {
			t.Errorf("StartText() missing %q:\n%s", want, start)
		}
	}
	// Custom preference value is NOT dumped into start text (only its name for lookup).
	if strings.Contains(start, "as a table") {
		t.Errorf("StartText() should only carry custom preference names, not values:\n%s", start)
	}
	p1 := PrependOnce("answer the user")
	p2 := PrependOnce(p1)
	if strings.Count(p2, StartMarker) != 1 {
		t.Fatalf("PrependOnce duplicated start text:\n%s", p2)
	}
}

func TestPrefsCommandAndCallerGate(t *testing.T) {
	isolatePrefs(t)
	t.Setenv("TZ", "UTC")

	run := func(gate CallerGate, args ...string) (string, error) {
		var cmd = NewCmd()
		if gate != nil {
			cmd = NewCmd(gate)
		}
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}

	out, err := run(nil, "set", "reports", "as a table", "--json")
	if err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}
	var setResp struct {
		OK    bool  `json:"ok"`
		Entry Entry `json:"entry"`
	}
	if err := json.Unmarshal([]byte(out), &setResp); err != nil || !setResp.OK || setResp.Entry.Name != "reports" {
		t.Fatalf("set json = %q, err=%v", out, err)
	}

	out, err = run(nil, "get", "reports", "--json")
	if err != nil || !strings.Contains(out, "as a table") {
		t.Fatalf("get = %q, err=%v", out, err)
	}

	out, err = run(nil, "list", "--json")
	if err != nil || !strings.Contains(out, `"schema_version":"bashy-user-prefs-v1"`) {
		t.Fatalf("list = %q, err=%v", out, err)
	}

	// Visitor gate blocks reading or writing preferences.
	visitorErr := errors.New("visitor cannot read personal preferences")
	if _, err := run(func() error { return visitorErr }, "list", "--json"); !errors.Is(err, visitorErr) {
		t.Fatalf("expected visitor refusal, got %v", err)
	}

	if out, err := run(nil, "forget", "reports", "--json"); err != nil || !strings.Contains(out, `"removed":true`) {
		t.Fatalf("forget = %q, err=%v", out, err)
	}

	// QuietWindow parsing.
	qw, err := ParseQuietTime("22:00 to 07:00, every day")
	if err != nil || qw.Off || qw.StartMin != 22*60 || qw.EndMin != 7*60 {
		t.Fatalf("ParseQuietTime = %+v, err=%v", qw, err)
	}
	if !qw.Contains(time.Date(2027, 1, 1, 23, 0, 0, 0, time.UTC)) || qw.Contains(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("QuietWindow.Contains mismatch")
	}
}
