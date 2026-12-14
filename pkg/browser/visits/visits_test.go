package visits

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/qiangli/yoke/pkg/shape/state"
)

func TestVisitStore(t *testing.T) {
	home := t.TempDir()
	var requests atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer trap.Close()
	address := trap.URL + "/read"
	if err := Record(home, address+"?token=secret#secret", "Example"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "shape", "visits.jsonl")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var got visit
	if err = json.Unmarshal(data, &got); err != nil || got.Address != address || got.Title != "Example" || got.Time.IsZero() {
		t.Fatalf("%s: %v", data, err)
	}
	if err = Record(home, "file:///private", "skipped"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetAuto(home, false); err != nil {
		t.Fatal(err)
	}
	if err = Record(home, address+"/more", "disabled"); err != nil {
		t.Fatal(err)
	}
	urls, err := URLs(home)
	if err != nil || !slices.Equal(urls, []string{address}) || requests.Load() != 0 {
		t.Fatalf("urls %v, requests %d: %v", urls, requests.Load(), err)
	}
}
