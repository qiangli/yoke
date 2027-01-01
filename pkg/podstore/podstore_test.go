package podstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChooseTable(t *testing.T) {
	empty := func() (string, error) { return "", nil }
	full := func() (string, error) { return "1 container(s) and 0 volume(s) in /x", nil }
	broken := func() (string, error) { return "", errors.New("permission denied") }
	never := func() (string, error) { t.Fatal("the look must not run"); return "", nil }
	for _, c := range []struct {
		name              string
		mode              string
		caller, ownExists bool
		look              func() (string, error)
		own               bool
		note              string
	}{
		{"fresh host", "", false, false, empty, true, ""},
		{"own store exists", "", false, true, never, true, ""},
		{"default store in use", "", false, false, full, false, "holds 1 container(s)"},
		{"cannot tell", "", false, false, broken, false, "cannot tell"},
		{"forced own over a used default", "own", false, false, never, true, ""},
		{"forced shared over an existing own", "shared", false, true, never, false, ""},
		{"caller wins over own", "own", true, true, never, false, ""},
		{"caller wins, nothing said", "", true, false, never, false, ""},
		{"unknown word is auto", "maybe", false, false, empty, true, ""},
	} {
		own, note := Choose(c.mode, c.caller, c.ownExists, c.look)
		if own != c.own || (c.note == "") != (note == "") || !strings.Contains(note, c.note) {
			t.Errorf("%s: own=%v note=%q", c.name, own, note)
		}
		if note != "" && (!strings.Contains(note, "BASHY_PODMAN_STORE=own") || !strings.Contains(note, "\nto go back: BASHY_PODMAN_STORE=shared")) {
			t.Errorf("%s: note lacks the settings: %q", c.name, note)
		}
	}
}

func TestCallerSet(t *testing.T) {
	none := func(string) string { return "" }
	for args, want := range map[string]bool{
		"ps -a":                             false,
		"--log-level debug run --rm img":    false,
		"run img sh -c --root":              false,
		"run --rm img --host 0.0.0.0":       false,
		"container run --rm img --url x":    false,
		"run -c 512 img":                    false,
		"ps -- --root /x":                   false,
		"run --rootfs /r /bin/true":         false,
		"--root /x ps":                      true,
		"ps --root /x":                      true,
		"run --root=/x img":                 true,
		"run --rm --root /x img":            true,
		"volume inspect v1 --connection c1": true,
		"-r ps":                             true,
		"-c c1 ps":                          true,
		"--log-level debug -c c1 ps":        true,
		"-D ps -r":                          false,
		"--log-level debug --runroot=/x ps": true,
		"--tmpdir /x ps":                    true,
		"--volumepath /x volume ls":         true,
		"--remote ps":                       true,
		"--url unix:///x ps":                true,
		"":                                  false,
	} {
		if got := CallerSet(strings.Fields(args), none); got != want {
			t.Errorf("%q: %v", args, got)
		}
	}
	for _, k := range []string{"CONTAINERS_STORAGE_CONF", "CONTAINERS_CONF_OVERRIDE"} {
		if !CallerSet([]string{"ps"}, func(q string) string { return map[string]string{k: "/x"}[q] }) {
			t.Errorf("%s must win", k)
		}
	}
}

func TestLookAndOwn(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(data, "run"))
	root := filepath.Join(data, "containers", "storage")
	look := func(confs ...string) (string, error) { return Look(1000, confs...) }
	if got, err := look(); got != "" || err != nil {
		t.Fatalf("no store: %q %v", got, err)
	}
	// What an initialised empty store looks like after everything was removed.
	for _, d := range []string{"overlay-containers", "overlay-images", "volumes", "libpod"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "overlay-containers", "containers.json"), []byte("[]"), 0o644)
	os.WriteFile(filepath.Join(root, "overlay-images", "images.json"), []byte("[]"), 0o644)
	os.WriteFile(filepath.Join(root, "db.sql"), []byte("x"), 0o644)
	if got, err := look(); got != "" || err != nil {
		t.Fatalf("empty store: %q %v", got, err)
	}
	imgManifest := filepath.Join(root, "overlay-images", "abc", "manifest")
	os.MkdirAll(filepath.Dir(imgManifest), 0o755)
	os.WriteFile(imgManifest, []byte("{}"), 0o644)
	if got, _ := look(); !strings.Contains(got, "0 container(s), 1 image(s) and 0 volume(s) in "+root) {
		t.Fatalf("image only: %q", got)
	}
	os.MkdirAll(filepath.Join(root, "volumes", "v1", "_data"), 0o755)
	if got, _ := look(); !strings.Contains(got, "0 container(s), 1 image(s) and 1 volume(s) in "+root) {
		t.Fatalf("volume: %q", got)
	}
	os.MkdirAll(filepath.Join(root, "overlay-containers", "c0ffee", "userdata"), 0o755)
	if got, _ := look(); !strings.Contains(got, "1 container(s), 1 image(s) and 1 volume(s)") {
		t.Fatalf("container: %q", got)
	}
	conf := filepath.Join(data, "storage.conf")
	os.WriteFile(conf, []byte("[storage]\n# graphroot = \"/else\"\ngraphroot = \""+root+"\"\n"), 0o644)
	if _, err := look(conf); err != nil {
		t.Fatalf("same root named: %v", err)
	}
	os.WriteFile(conf, []byte("[storage]\n  graphroot = \"/else\"\n"), 0o644)
	if _, err := look(conf); err == nil {
		t.Fatal("a moved store must be 'cannot tell'")
	}
	own := Own(1000)
	for _, p := range own.Flags() {
		if strings.HasPrefix(p, "/") && (strings.HasPrefix(p, root) || !strings.Contains(p, "bashy-containers")) {
			t.Errorf("own path %q", p)
		}
	}
	if r := Own(0); r.Root != "/var/lib/bashy-containers/storage" || r.TmpDir != "/run/bashy-containers/libpod" {
		t.Errorf("root's own store: %+v", r)
	}
}

func TestPickSaysItOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("reads the paths of the current user; not as root")
	}
	data := t.TempDir()
	for k, v := range map[string]string{"XDG_DATA_HOME": data, "XDG_RUNTIME_DIR": data, "XDG_CACHE_HOME": filepath.Join(data, "cache"), "HOME": data,
		"BASHY_PODMAN_STORE": "", "CONTAINERS_STORAGE_CONF": "", "CONTAINERS_CONF_OVERRIDE": ""} {
		t.Setenv(k, v)
	}
	cache, _ := os.UserCacheDir()
	none := filepath.Join(data, "none.conf")
	vol := filepath.Join(data, "containers", "storage", "volumes", "v1", "_data")
	os.MkdirAll(vol, 0o755)
	if s := Pick([]string{"ps"}, none); s != nil {
		t.Fatalf("used default store: %+v", s)
	}
	note, err := os.ReadFile(filepath.Join(cache, "bashy", "podman-store-note"))
	if err != nil || !strings.Contains(string(note), "1 volume(s)") {
		t.Fatalf("note: %q %v", note, err)
	}
	if _, err := os.Stat(vol); err != nil {
		t.Fatal("the look changed the default store")
	}
	t.Setenv("BASHY_PODMAN_STORE", "own")
	if s := Pick([]string{"ps"}, none); s == nil || s.Root != filepath.Join(data, "bashy-containers", "storage") {
		t.Fatalf("forced own: %+v", s)
	}
	if s := Pick([]string{"--root", "/x", "ps"}, none); s != nil {
		t.Fatalf("caller's --root must win: %+v", s)
	}
	// Apply: store flags and file locks together, or neither.
	conf := "# x\n[engine]\nruntime = \"crun\"\n"
	args, got := Apply([]string{"run", "x"}, conf)
	if want := append(Own(os.Geteuid()).Flags(), "run", "x"); strings.Join(args, " ") != strings.Join(want, " ") || got != "# x\n[engine]\nlock_type = \"file\"\nruntime = \"crun\"\n" {
		t.Fatalf("own: %q\n%s", args, got)
	}
	for _, tc := range [][2]string{{"shared", conf}, {"own", "[network]\n"}} {
		t.Setenv("BASHY_PODMAN_STORE", tc[0])
		if args, got := Apply([]string{"ps"}, tc[1]); len(args) != 1 || got != tc[1] {
			t.Fatalf("%s with %q must change nothing: %q %q", tc[0], tc[1], args, got)
		}
	}
}
