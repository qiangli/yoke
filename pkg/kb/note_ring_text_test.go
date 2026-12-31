package kb

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A note made from a transcript keeps lines of base64 without a header only
// in the ring that stays with the agent. In a ring whose store is committed
// or shared, such lines are masked in what is stored.
func TestNoteFromTranscriptByRing(t *testing.T) {
	var raw []byte
	sum := sha256.Sum256([]byte("lines of a made-up key"))
	for len(raw) < 5*48 {
		raw = append(raw, sum[:]...)
		sum = sha256.Sum256(sum[:])
	}
	var lines []string
	for i := 0; i < 5; i++ {
		lines = append(lines, base64.StdEncoding.EncodeToString(raw[i*48:(i+1)*48]))
	}
	in, _ := json.Marshal(Transcript{Episode: "ep-9", Turn: 1, Messages: []TranscriptMessage{
		{Role: "user", Content: "what is in the file"},
		{Role: "tool", Content: "lines 5 to 9:\n" + strings.Join(lines, "\n") + "\nend"},
	}})
	// Each ring gets a place of its own for this test; "dir" is a store
	// named by its folder, which may be a committed one.
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	host, agent, named := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("BASHY_KB_DIR", host)
	t.Setenv(AgentDataDirEnv, agent)
	for _, c := range []struct {
		ring, root string
		args       []string
	}{
		{"agent", agent, []string{"--ring", "agent"}},
		{"repo", work, []string{"--ring", "repo"}},
		{"host", host, []string{"--ring", "host"}},
		{"dir", named, []string{"--dir", named}},
	} {
		cmd := NewKBCmd()
		var out, errOut bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetIn(bytes.NewReader(in))
		cmd.SetArgs(append(c.args, "note", "add", "--candidate", "--json", "--transcript", "-"))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ring %s: %v %s", c.ring, err, &errOut)
		}
		stored := ""
		_ = filepath.WalkDir(c.root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				b, _ := os.ReadFile(path)
				stored += string(b)
			}
			return nil
		})
		if !strings.Contains(stored, "lines 5 to 9:") {
			t.Fatalf("ring %s: the note is not in its store: %s", c.ring, &out)
		}
		shown := strings.Contains(stored+out.String(), lines[2])
		if keep := c.ring == "agent"; shown != keep {
			t.Errorf("ring %s: encoded lines shown = %v, want %v", c.ring, shown, keep)
		}
	}

	tr := &Transcript{Messages: []TranscriptMessage{{Role: "tool", Content: strings.Join(lines, "\n")}}}
	if _, body := tr.Distill(); strings.Contains(body, lines[2]) {
		t.Error("Distill, which is not told where the text goes, kept the encoded lines")
	}
}
