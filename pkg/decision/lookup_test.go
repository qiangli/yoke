package decision

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLookupJournal(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	options := []Option{{ID: "allow"}, {ID: "deny"}}
	key := KeyOf("Run the checks?", options)
	assert := func(key, want string) {
		t.Helper()
		r, found, err := Lookup(key)
		if err != nil || found != (want != "") || r.ID != want {
			t.Fatalf("Lookup = %q, %v, %v; want %q", r.ID, found, err, want)
		}
	}
	assert(key, "")
	for _, r := range []Record{
		{ID: "first", Question: "Run the checks?", Options: options},
		{ID: "other", Question: "Run the checks?", Options: []Option{{ID: "deny"}, {ID: "allow"}}},
		{ID: "last", Question: "Run   the checks?", Options: options, At: time.Unix(1, 0)},
	} {
		if err := Append(r); err != nil {
			t.Fatal(err)
		}
	}
	assert(key, "last")
	assert(KeyOf("different?", options), "")
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{"); err != nil {
		t.Fatal(err)
	}
	assert(key, "last")
	if _, err := f.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Lookup(key); err == nil || !strings.Contains(err.Error(), "malformed journal row 4") {
		t.Fatalf("complete malformed row: %v", err)
	}
}
