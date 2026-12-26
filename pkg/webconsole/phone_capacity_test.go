package webconsole

import (
	"bytes"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPhoneStartConcurrentCapacity(t *testing.T) {
	var tr phoneStartTracker
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := tr.reserveStart(); ok {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 5 {
		t.Fatalf("allowed %d simultaneous starts before any recorded", allowed.Load())
	}
}
func TestPhoneStartBoundedFlights(t *testing.T) {
	var tr phoneStartTracker
	initial, _ := tr.claim("device", "existing")
	for n := range phoneStartMaxCached + 1 {
		key := strconv.Itoa(n)
		flight, owner := tr.claim("device", key)
		if owner {
			tr.release("device", key, flight, false, phoneStartOutcome{})
		}
	}
	if flight, owner := tr.claim("device", "existing"); owner || flight != initial {
		t.Fatal("failed requests evicted a launch still in progress")
	}
}
func TestPhoneTeamWriteNoOrigin(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	_, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
	for _, duplicates := range []bool{false, true} {
		r := managedPhoneReq("POST", "/api/team/add", `{"name":"yara-tm"}`, c)
		if duplicates {
			r.Header.Add("Origin", r.Header.Get("Origin"))
		} else {
			r.Header.Del("Origin")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("ambiguous origin (duplicate %v) allowed, got %d", duplicates, w.Code)
		}
	}
}
func TestPhoneAuditDiskFailure(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(bad, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_AUDIT", filepath.Join(bad, "audit"))
	var buf bytes.Buffer
	prior := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prior)
	auditPhoneTeam("stop", device{Name: "private-phone"}, "ok", "private-member")
	if !strings.Contains(buf.String(), "audit") || strings.Contains(buf.String(), "private") {
		t.Fatal("expected a generic audit error")
	}
}
