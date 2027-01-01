// Package podstore chooses the container store of bashy's pinned podman
// engine on Linux. That engine is a static build; on a store it shares with a
// distribution podman the two disagree about the shared-memory locks, so it
// gets a store of its own (with file locks) unless somebody's containers,
// images or volumes already live in the default one. Nothing is moved or deleted.
package podstore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Store is one set of podman storage paths.
type Store struct{ Root, RunRoot, TmpDir, Volumes string }

// Flags are the global podman flags that select the store; podman repeats
// them in the cleanup command of every container it starts.
func (s Store) Flags() []string {
	return []string{"--root", s.Root, "--runroot", s.RunRoot, "--tmpdir", s.TmpDir, "--volumepath", s.Volumes}
}

func dirs(uid int) (data, run string) {
	if uid == 0 {
		return "/var/lib", "/run"
	}
	if data = os.Getenv("XDG_DATA_HOME"); data == "" {
		home, _ := os.UserHomeDir()
		data = filepath.Join(home, ".local", "share")
	}
	if run = os.Getenv("XDG_RUNTIME_DIR"); run == "" {
		run = filepath.Join(os.TempDir(), fmt.Sprintf("bashy-run-%d", uid))
	}
	return data, run
}

// Own is the store only bashy's engine uses: beside the user's usual one,
// outside bashy's home and cache (which bashy's cleaning may empty).
func Own(uid int) Store {
	data, run := dirs(uid)
	base, rt := filepath.Join(data, "bashy-containers"), filepath.Join(run, "bashy-containers")
	return Store{filepath.Join(base, "storage"), filepath.Join(rt, "storage"), filepath.Join(rt, "libpod"), filepath.Join(base, "volumes")}
}

// CallerSet reports that the caller named a store, a remote engine or a
// configuration itself; bashy then adds nothing.
func CallerSet(args []string, getenv func(string) string) bool {
	if getenv("CONTAINERS_STORAGE_CONF") != "" || getenv("CONTAINERS_CONF_OVERRIDE") != "" {
		return true
	}
	var sub string
	value := false // the previous word was a flag that may take the next as its value
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			if value {
				value = false
				continue
			}
			switch sub {
			case "":
				sub = a
			case "container", "system":
				sub += " " + a
			case "run", "create", "exec", "container run", "container create", "container exec", "unshare", "system unshare":
				return false // a is the image, container or command; words after it are its own
			}
			continue
		}
		name, _, eq := strings.Cut(a, "=")
		switch name {
		case "--root", "--runroot", "--tmpdir", "--volumepath", "--remote", "--url", "--connection", "--host":
			return true
		case "-r", "-c":
			if sub == "" {
				return true
			}
		}
		value = !eq && !boolFlag(name)
	}
	return false
}

func boolFlag(name string) bool {
	switch name {
	case "-D", "--debug", "--noout", "--transient-store", "--trace", "--syslog",
		"--rm", "-d", "--detach", "-i", "--interactive", "-t", "--tty", "-it", "-ti", "-dit",
		"--privileged", "--init", "--read-only", "--replace", "-q", "--quiet":
		return true
	}
	return false
}

// Look says what the default store of this user holds, reading directory
// names only: it opens no database and takes no lock. storageConfs are the
// storage.conf files the engine will read; one that moves the store, or a
// store that cannot be read, is an error ("cannot tell").
//
// Gap: a pod with no container at all (made with --infra=false and still
// empty) leaves no directory; only the database knows it, and this look
// opens no database. Such a pod alone does not keep the default store.
func Look(uid int, storageConfs ...string) (string, error) {
	data, _ := dirs(uid)
	root := filepath.Join(data, "containers", "storage")
	for _, f := range storageConfs {
		b, _ := os.ReadFile(f)
		for _, line := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			k = strings.TrimSpace(k)
			system := strings.HasPrefix(f, "/etc/") || strings.HasPrefix(f, "/usr/") // its graphroot is root's only
			if (k == "graphroot" && (uid == 0 || !system) || k == "rootless_storage_path" && uid != 0) && strings.Trim(v, ` "'`) != root {
				return "", fmt.Errorf("%s sets %s", f, strings.TrimSpace(line))
			}
		}
	}
	if _, err := os.ReadDir(root); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	c, _ := filepath.Glob(filepath.Join(root, "*-containers", "*", "userdata"))
	m, _ := filepath.Glob(filepath.Join(root, "*-images", "*", "manifest"))
	v, _ := filepath.Glob(filepath.Join(root, "volumes", "*", "_data"))
	if len(c)+len(m)+len(v) == 0 {
		return "", nil
	}
	return fmt.Sprintf("%d container(s), %d image(s) and %d volume(s) in %s", len(c), len(m), len(v), root), nil
}

const risk = "so bashy keeps using it; shared with a system podman, cleanup processes can hang there for ever. " +
	"To give bashy its own store (nothing is moved; what is in the default store is then no longer listed by bashy): BASHY_PODMAN_STORE=own\n" +
	"to go back: BASHY_PODMAN_STORE=shared"

// Choose is the choice table. mode is $BASHY_PODMAN_STORE; look runs only
// when nothing else decides. note is what the person should read once.
func Choose(mode string, callerSet, ownExists bool, look func() (string, error)) (own bool, note string) {
	switch {
	case callerSet || mode == "shared":
		return false, ""
	case mode == "own" || ownExists:
		return true, ""
	}
	found, err := look()
	switch {
	case err != nil:
		return false, fmt.Sprintf("bashy podman: cannot tell what the default container store holds (%v), %s", err, risk)
	case found != "":
		return false, fmt.Sprintf("bashy podman: the default container store holds %s, %s", found, risk)
	}
	return true, ""
}

// Pick applies Choose for one call of the pinned engine: nil means the shared
// default store exactly as before. The note goes to stderr once (again when
// its text changes), remembered in bashy's cache. No storageConfs means the
// usual files.
func Pick(args []string, storageConfs ...string) *Store {
	uid := os.Geteuid()
	cache, _ := os.UserCacheDir()
	noteFile := filepath.Join(cache, "bashy", "podman-store-note")
	if len(storageConfs) == 0 {
		conf, _ := os.UserConfigDir()
		storageConfs = []string{"/usr/share/containers/storage.conf", "/etc/containers/storage.conf", filepath.Join(conf, "containers", "storage.conf")}
	}
	s := Own(uid)
	_, err := os.Stat(s.Root)
	own, note := Choose(strings.TrimSpace(os.Getenv("BASHY_PODMAN_STORE")), CallerSet(args, os.Getenv), err == nil,
		func() (string, error) { return Look(uid, storageConfs...) })
	if old, _ := os.ReadFile(noteFile); note != "" && string(old) != note {
		fmt.Fprintln(os.Stderr, note)
		_ = os.MkdirAll(filepath.Dir(noteFile), 0o755)
		_ = os.WriteFile(noteFile, []byte(note), 0o644)
	}
	if !own {
		return nil
	}
	return &s
}

// Apply is the one call for every place that starts the pinned engine (yoke's
// engine package and bashy's two podman adapters), so that they all choose the
// same store on one computer. args are the caller's podman words, conf the
// containers.conf override that place would write. With the own store it
// returns the store flags before args and conf with file locks; otherwise both
// unchanged. Call it before the process sets any CONTAINERS_* variable itself.
func Apply(args []string, conf string) ([]string, string) {
	const engine = "[engine]\n"
	if !strings.Contains(conf, engine) {
		return args, conf // no place for the lock type: no own store either
	}
	s := Pick(args)
	if s == nil {
		return args, conf
	}
	return append(s.Flags(), args...), strings.Replace(conf, engine, engine+"lock_type = \"file\"\n", 1)
}
