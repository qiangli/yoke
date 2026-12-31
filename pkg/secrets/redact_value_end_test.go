package secrets

import (
	"strings"
	"testing"
)

// Where a value ends does not depend on its length, on percent escapes in it,
// or on the pieces it arrives in.
func TestValueEndInOneTextAndInPieces(t *testing.T) {
	const part = "a1B2c3D4e5"
	for name, c := range map[string]struct{ before, key, after string }{
		"sk- key":         {"use ", "sk-" + strings.Repeat(part, 60), " now\n"},
		"github token":    {"use ", "ghp_" + strings.Repeat(part, 60), "\nnext"},
		"named token":     {"token: ", "eyJ" + strings.Repeat(part+".", 60), " now\n"},
		"bearer":          {"Authorization: Bearer ", strings.Repeat(part+"/", 60), "\"}"},
		"named, escaped":  {"/cb?access_token=", strings.Repeat(part+"%2B%2f", 40) + "%3D%3D", "&next=/home"},
		"escaped twice":   {"token=", strings.Repeat(part+"%252F", 40), " now"},
		"other escape":    {"token=", strings.Repeat(part, 40), "%26next%3Dhome"},
		"cut escape":      {"token=", strings.Repeat(part, 40), "%2"},
		"sk- key, escape": {"use ", "sk-" + strings.Repeat(part+"%2D%5F", 40), "%20now"},
		"short, escaped":  {"token=", part + "%2B" + part + "%3D", "&next=1"},
		"end of output":   {"use ", "sk-" + strings.Repeat(part, 60), ""},
		"just the limit":  {"use ", "sk-" + strings.Repeat("aB3x", 64)[:253], " now"},
		"short":           {"use ", "sk-" + strings.Repeat(part, 4), " now, a1B2 stays\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := NewRedactor()
			if err := r.SetShapeMode(ShapeMask); err != nil {
				t.Fatal(err)
			}
			text := c.before + c.key + c.after
			check := func(how, got string) {
				t.Helper()
				if !strings.HasPrefix(got, c.before+"[redacted:") || !strings.HasSuffix(got, "]"+c.after) || strings.Count(got, "[redacted:") != 1 {
					t.Errorf("%s: %q", how, got)
				}
			}
			check("whole", string(r.Redact([]byte(text))))
			// Every size of piece, so every place is cut once.
			for size := range len(text) + 1 {
				if size == 0 {
					continue
				}
				var out strings.Builder
				w := r.Writer(&out)
				for rest := text; rest != ""; {
					n := min(size, len(rest))
					if _, err := w.Write([]byte(rest[:n])); err != nil {
						t.Fatal(err)
					}
					rest = rest[n:]
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				check("in pieces", out.String())
			}
		})
	}
}
