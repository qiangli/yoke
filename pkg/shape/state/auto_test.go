package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDecisionLogRoundTrip(t *testing.T) {
	home := t.TempDir()
	legacy := AutoDecision{Time: time.Now().UTC(), Event: "trigger", Result: "wish"}
	full := AutoDecision{Time: legacy.Time, Event: "undo", Result: "activated", Rev: "r1", Base: "r0", Principal: "user", Line: "owner", Agent: "binding", Problem: "todo:1", Why: "reason", Expect: "prediction", By: "person"}
	raw, err := json.Marshal(legacy)
	if err != nil || strings.Contains(string(raw), "principal") || strings.Contains(string(raw), "expect") {
		t.Fatalf("legacy record: %s %v", raw, err)
	}
	for _, d := range []AutoDecision{legacy, full} {
		if err := LogAuto(home, d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadAutoLog(home)
	if err != nil || len(got) != 2 || got[0] != legacy || got[1] != full {
		t.Fatalf("round trip: %+v %v", got, err)
	}
}

func TestAutoEnabled(t *testing.T) {
	home := t.TempDir()
	if AutoEnabled(home) {
		t.Fatal("automation is enabled with no marker files")
	}
	dir := filepath.Join(home, "shape")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"auto.on", "auto.off"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if want := name == "auto.on"; AutoEnabled(home) != want {
			t.Fatalf("automation enabled = %t after creating %s, want %t", !want, name, want)
		}
	}
}

func TestSetAuto(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "shape")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	off := filepath.Join(dir, "auto.off")
	if err := os.WriteFile(off, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetAuto(home, true); err != nil {
		t.Fatal(err)
	}
	if !AutoEnabled(home) {
		t.Fatal("automation stayed off after being enabled")
	}
	if _, err := os.Stat(off); !os.IsNotExist(err) {
		t.Fatalf("legacy off marker remains: %v", err)
	}
	if err := SetAuto(home, false); err != nil {
		t.Fatal(err)
	}
	if AutoEnabled(home) {
		t.Fatal("automation stayed on after being disabled")
	}
	if _, err := os.Stat(filepath.Join(dir, "auto.on")); !os.IsNotExist(err) {
		t.Fatalf("opt-in marker remains: %v", err)
	}
}
