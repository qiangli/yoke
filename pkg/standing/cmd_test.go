package standing

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandingCLICountersignAndVerify(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	write := func(v any) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "record.json")
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(args ...string) (string, error) {
		cmd := NewCmd()
		var out bytes.Buffer
		cmd.SetArgs(append([]string{"--json"}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	r := Record{Work: measuredWork()}
	if _, err := run("sign", "--as", r.Work.Owner, write(r)); err == nil {
		t.Fatal("signed hand-entered rating")
	}
	if err := r.Sign(r.Work.Peer, testFeedKey(t)); err != nil {
		t.Fatal(err)
	}
	pending := write(r)
	if out, err := run("verify", "--owner", r.Work.Owner, "--seat", r.Work.Seat, pending); err != nil || strings.TrimSpace(out) != `{"records":[]}` {
		t.Fatalf("partial: %s, %v", out, err)
	}
	out, err := run("sign", "--as", r.Work.Owner, pending)
	if err != nil {
		t.Fatal(err)
	}
	var full Record
	if err := json.Unmarshal([]byte(out), &full); err != nil {
		t.Fatal(err)
	}
	if err := full.Verify(); err != nil {
		t.Fatal(err)
	}
	known := write(map[string]string{r.Work.Peer: r.Signatures[0].Pubkey})
	path := write(full)
	out, err = run("verify", "--owner", r.Work.Owner, "--seat", r.Work.Seat, "--known", known, pending, path, path)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct{ Records []Verified }
	if err := json.Unmarshal([]byte(out), &summary); err != nil || len(summary.Records) != 1 || !summary.Records[0].Signers[0].Known || summary.Records[0].Signers[1].Known {
		t.Fatalf("verify: %s, %v", out, err)
	}
	full.Work.Score = 0.5
	out, err = run("verify", "--owner", r.Work.Owner, "--seat", r.Work.Seat, write(full), path)
	var result selection
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || len(result.Records) != 1 || result.Skipped != 1 || !strings.Contains(out, "invalid signature") {
		t.Fatalf("tamper: %s %v", out, err)
	}
}
