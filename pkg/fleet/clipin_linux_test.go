package fleet

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCopyToolPinRunningBinary(t *testing.T) {
	if os.Getenv("FLEET_PIN_SLEEP_HELPER") == "1" {
		time.Sleep(time.Minute)
		return
	}
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dst, _, err := CopyToolPin("tool", src, dir)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(dst, "-test.run=^TestCopyToolPinRunningBinary$")
	child.Env = append(os.Environ(), "FLEET_PIN_SLEEP_HELPER=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()

	update := filepath.Join(t.TempDir(), filepath.Base(src))
	if err := os.WriteFile(update, []byte("new version"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CopyToolPin("tool", update, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new version" {
		t.Fatalf("replacement contains %q", got)
	}
}
