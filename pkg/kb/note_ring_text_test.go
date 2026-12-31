package kb

import (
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
	for _, ring := range []string{"agent", "repo", "host"} {
		dir := t.TempDir()
		out, err := run(t, dir, string(in), "--ring", ring, "note", "add", "--candidate", "--json", "--transcript", "-")
		if err != nil {
			t.Fatalf("ring %s: %v %s", ring, err, out)
		}
		stored := out
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				b, _ := os.ReadFile(path)
				stored += string(b)
			}
			return nil
		})
		if !strings.Contains(stored, "lines 5 to 9:") {
			t.Fatalf("ring %s: the note is not in what was read: %s", ring, out)
		}
		shown := strings.Contains(stored, lines[2])
		if keep := ring == "agent"; shown != keep {
			t.Errorf("ring %s: encoded lines shown = %v, want %v", ring, shown, keep)
		}
	}
}
