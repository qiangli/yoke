// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package advice

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestOpenEffects(t *testing.T) {
	const w = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	for _, tc := range []struct {
		path string
		flag int
		want string
	}{
		{"n", w, "write"}, {"/tmp/n", os.O_WRONLY | os.O_APPEND, "write"}, {"n", os.O_RDWR, "write"},
		{"/dev/../tmp/n", w, "write"}, {"/dev/null/../x", w, "write"}, {"/dev/fd/x", w, "write"}, {"/dev/fd/5", w, "write"}, {"/dev/stdin", w, "write"}, {"/dev/fd/", w, "write"}, {"/dev/sda", w, "write"},
		{"/dev/null", w, "pure"}, {"/dev/stderr", w, "pure"}, {"/dev/fd/2", w, "pure"}, {"n", os.O_RDONLY, "pure"},
		{"/dev/tcp/h/80", os.O_RDWR, "net"}, {"/dev/udp/h/53", w, "net"},
	} {
		if got := strings.Join(OpenEffects(tc.path, tc.flag), ","); got != tc.want {
			t.Errorf("OpenEffects(%q, %#x) = %s, want %s", tc.path, tc.flag, got, tc.want)
		}
	}
}

func TestNativeEffects(t *testing.T) {
	for name, want := range map[string]string{
		"strings.ToUpper": "pure", "encoding/json.Marshal": "pure", "math/rand.Int": "pure", "fmt.Println": "pure",
		"os.ReadFile": "read", "os.Args": "read", "path/filepath.Glob": "read",
		"os.Remove": "", "os.WriteFile": "", "os.Create": "", "os.OpenFile": "", "os/exec.Command": "", "net/http.Get": "",
		"syscall.Unlink": "", "io/ioutil.WriteFile": "", "plugin.Open": "", "example.org/strings.Do": "", "stringsx.Do": "", "strings": "",
		"runtime/debug.WriteHeapDump": "", "log/syslog.New": "", "testing.Main": "",
	} {
		if got := strings.Join(NativeEffects(name), ","); got != want {
			t.Errorf("NativeEffects(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestCarryCapOnlyNarrows(t *testing.T) {
	read, _ := ParseCap("read")
	both, _ := ParseCap("read,write")
	set := WithCap(context.Background(), both)
	if c, ok := CapFrom(CarryCap(set, WithCap(context.Background(), read))); !ok || c.String() != "read" {
		t.Errorf("carried cap = %v, %v; want read", c, ok)
	}
	if _, ok := CapFrom(CarryCap(context.Background(), context.Background())); ok {
		t.Error("a cap appeared from nowhere")
	}
}
