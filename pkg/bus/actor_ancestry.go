package bus

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// ProcessHasAncestor reports whether anchor is this process or one of its
// parents. The bound and cycle check fail closed on corrupt process metadata.
func ProcessHasAncestor(anchor int) bool {
	return processHasAncestor(anchor)
}

func processHasAncestor(anchor int) bool {
	if anchor <= 0 {
		return false
	}
	return NearestAncestor(func(pid int) bool { return pid == anchor }) != 0
}

// ParentProcess returns pid's parent; every ancestry walk goes through it.
// A test suite run inside an agent session replaces it with one that finds
// no parent, so the harness above `go test` is never taken for the caller of
// the tests (bashy story 2c0c0c11): the suite then sees what a plain shell
// sees. Production never changes it.
var ParentProcess = parentProcessID

// NearestAncestor finds the first matching process, starting with this one.
// A nested worker must not inherit the identity of an outer chat.
func NearestAncestor(matches func(int) bool) int {
	pid := os.Getpid()
	seen := make(map[int]bool)
	for depth := 0; pid > 0 && depth < 128; depth++ {
		if matches(pid) {
			return pid
		}
		if seen[pid] {
			return 0
		}
		seen[pid] = true
		parent, ok := ParentProcess(pid)
		if !ok || parent == pid {
			return 0
		}
		pid = parent
	}
	return 0
}

// ancestorNamed returns the nearest ancestor of this process whose executable
// is one of names, which is how a command run by an agent harness finds the
// harness itself: the harness is not this command's parent (a shell sits in
// between) but it is always above it. Names compare without directory, case or
// a Windows .exe suffix. The walk is bounded like processHasAncestor.
func ancestorNamed(names ...string) (int, bool) {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		if n = processBaseName(n); n != "" {
			want[n] = true
		}
	}
	if len(want) == 0 {
		return 0, false
	}
	pid := os.Getpid()
	seen := make(map[int]bool)
	for depth := 0; pid > 1 && depth < 128; depth++ {
		if seen[pid] {
			return 0, false
		}
		seen[pid] = true
		parent, ok := ParentProcess(pid)
		if !ok || parent == pid || parent <= 1 {
			return 0, false
		}
		if name, ok := processName(parent); ok && want[processBaseName(name)] {
			return parent, true
		}
		// A tool installed as versions/<number> runs under that file name;
		// the name it was started as is the one a caller knows.
		if name, ok := processInvokedName(parent); ok && want[processBaseName(name)] {
			return parent, true
		}
		pid = parent
	}
	return 0, false
}

func processBaseName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		return ""
	}
	name = strings.ToLower(filepath.Base(name))
	return strings.TrimSuffix(name, ".exe")
}

// processInvokedName returns argv[0] of pid where the platform exposes it.
var processInvokedName = func(int) (string, bool) { return "", false }

// Actual executable and at most the invocation name and two verb words.
var processCommand = func(int) (string, []string) { return "", nil }

func commandPrefix(raw []byte, count int) []string {
	var args []string
	for len(args) < min(count, 3) {
		arg, rest, ok := bytes.Cut(raw, []byte{0})
		if !ok {
			break
		}
		args = append(args, string(arg))
		raw = rest
	}
	return args
}
