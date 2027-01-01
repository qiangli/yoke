package chat

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTaskCaptureAfterKill(t *testing.T) {
	if os.Getenv("TEST_CAPTURE_KILL") == "1" {
		c, err := newTaskCapture()
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte("child output"))
		fmt.Println(c.path)
		time.Sleep(30 * time.Second)
		return
	}
	dir := t.TempDir()
	t.Setenv("BASHY_ROOM_DIR", dir)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTaskCaptureAfterKill$")
	cmd.Env = append(os.Environ(), "TEST_CAPTURE_KILL=1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	path, err := bufio.NewReader(pipe).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	path = strings.TrimSpace(path)
	if filepath.Dir(path) != dir {
		t.Fatal(path)
	}
	start := func() *taskCapture {
		c, err := newTaskCapture()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.close)
		return c
	}
	live := start()
	if _, err = os.Stat(path); err != nil {
		t.Fatal("live capture removed", err)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	if _, err = os.Stat(path); err != nil {
		t.Fatal("expected orphan before next start", err)
	}
	start()
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("orphan left behind")
	}
	if _, err = os.Stat(live.path); err != nil {
		t.Fatal("other live capture removed", err)
	}
}

func TestTaskCaptureRotation(t *testing.T) {
	t.Run("native", func(t *testing.T) { testRotation(t, false) })
	t.Run("open-file", func(t *testing.T) { testRotation(t, true) })
}
func testRotation(t *testing.T, forceInPlace bool) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	c, err := newTaskCapture()
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	v, err := OpenCapture(c.path, ViewerCaptureLimit)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if forceInPlace {
		c.inPlace = true
		v.inPlace = true
	}
	for _, text := range []string{strings.Repeat("a", 32<<10), strings.Repeat("b", 32<<10), "visible after rotation", " and still live"} {
		c.Write([]byte(text))
		data, _, _, err := v.ReadUpdate(false)
		if err != nil || !strings.HasSuffix(string(data), text) {
			t.Fatal("lost output", err)
		}
		st, err := os.Stat(c.path)
		if err != nil || st.Size() > 32<<10 || runtime.GOOS != "windows" && st.Mode().Perm()&0077 != 0 {
			t.Fatal(st, err)
		}
	}
}
