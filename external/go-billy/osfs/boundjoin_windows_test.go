//go:build windows

package osfs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestBoundJoinWindowsVolumes(t *testing.T) {
	root := t.TempDir()
	volume := filepath.VolumeName(root)
	other := "Z:"
	if strings.EqualFold(volume, other) {
		other = "Y:"
	}
	for _, p := range []string{other + `\secret`, `\\invalid-host\share\secret`} {
		t.Run(p, func(t *testing.T) {
			if _, err := boundJoin(root, p); !errors.Is(err, ErrPathEscape) {
				t.Fatalf("boundJoin(%q): got %v, want ErrPathEscape", p, err)
			}
		})
	}
}

func TestBoundJoinWindowsOutsideLinks(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "BoundRootLongName")
	outside := filepath.Join(parent, "BoundRootLongNameOutside")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	short, err := shortWindowsPath(outside)
	targets := []struct{ name, path string }{
		{"link", outside},
		{"case", strings.ToUpper(outside)},
	}
	if err == nil && !strings.EqualFold(short, outside) {
		targets = append(targets, struct{ name, path string }{"short", short})
	} else {
		t.Logf("8.3 alias unavailable: %v", err)
	}
	for _, target := range targets {
		t.Run(target.name, func(t *testing.T) {
			link := filepath.Join(root, "link-"+target.name)
			if err := os.Symlink(target.path, link); err != nil {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			fs := New(root, WithBoundOS())
			f, err := fs.Open(filepath.Join(filepath.Base(link), "secret"))
			if err == nil {
				f.Close()
				t.Fatal("opened outside file through link")
			}
		})
	}
	if err != nil || strings.EqualFold(short, outside) {
		t.Run("short", func(t *testing.T) { t.Skip("8.3 alias unavailable") })
	}
}

func shortWindowsPath(path string) (string, error) {
	in, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 32768)
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetShortPathNameW")
	n, _, callErr := proc.Call(uintptr(unsafe.Pointer(in)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 || n >= uintptr(len(buf)) {
		return "", callErr
	}
	return syscall.UTF16ToString(buf[:n]), nil
}
