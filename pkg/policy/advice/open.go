// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package advice

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/atlas"
)

// OpenEffects returns the effects of the shell opening path itself, as a
// redirection does: no command is dispatched, so the atlas has no say. Writing
// to a stream the shell already holds, or to the null device, changes nothing.
// Reading is not governed here.
func OpenEffects(path string, flag int) []string {
	if strings.HasPrefix(path, "/dev/tcp/") || strings.HasPrefix(path, "/dev/udp/") {
		return []string{atlas.EffNet}
	}
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) == 0 {
		return []string{atlas.EffPure}
	}
	if path == os.DevNull {
		return []string{atlas.EffPure}
	}
	switch path {
	case "/dev/null", "/dev/tty", "/dev/stdout", "/dev/stderr", "/dev/fd/1", "/dev/fd/2":
		return []string{atlas.EffPure}
	}
	// Not the other descriptors: opening /dev/fd/5 for writing can open the
	// file behind it anew, also when descriptor 5 was opened for reading.
	// Writing to an open descriptor itself is `>&5` and opens nothing.
	return []string{atlas.EffWrite}
}

// nativePure are Go packages whose members only compute, or write to a stream
// the caller hands them. A trailing slash takes in every package below.
var nativePure = []string{
	"bufio", "bytes", "cmp", "container/", "context", "crypto/hmac", "crypto/md5", "crypto/rand", "crypto/sha1", "crypto/sha256", "crypto/sha512",
	"encoding/", "errors", "fmt", "hash", "hash/", "html", "iter", "log", "maps", "math", "math/", "net/netip", "net/url", "path", "regexp", "regexp/",
	"runtime", "slices", "sort", "strconv", "strings", "sync", "sync/atomic", "text/tabwriter", "time", "unicode", "unicode/",
}

// nativeRead are the members of mixed packages that change nothing.
var nativeRead = map[string][]string{
	"os": {"Args", "DirFS", "Environ", "Exit", "ExpandEnv", "Getenv", "LookupEnv", "File", "FileInfo", "FileMode", "Getegid", "Geteuid", "Getgid", "Getpid", "Getppid", "Getuid",
		"Getwd", "Hostname", "IsExist", "IsNotExist", "IsPermission", "Lstat", "Open", "PathError", "PathSeparator", "ReadDir",
		"ReadFile", "Readlink", "SameFile", "Stat", "Stderr", "Stdin", "Stdout", "TempDir", "UserHomeDir", "DevNull",
		"ErrExist", "ErrInvalid", "ErrNotExist", "ErrPermission", "ErrClosed"},
	"io":            {"*"},
	"io/fs":         {"*"},
	"path/filepath": {"*"},
}

// NativeEffects returns the effects of using an imported Go package member,
// named IMPORT/PATH.Member, or nil when bashy does not know them. Like a
// command the atlas does not know, nil is denied under a cap unless the author
// vouches for it with @effects.
func NativeEffects(name string) []string {
	i := strings.LastIndex(name, "/") + 1
	dot := strings.Index(name[i:], ".")
	if dot < 0 {
		return nil
	}
	pkg, member := name[:i+dot], name[i+dot+1:]
	if members, ok := nativeRead[pkg]; ok {
		first, _, _ := strings.Cut(member, ".")
		if members[0] == "*" || slices.Contains(members, first) {
			return []string{atlas.EffRead}
		}
		return nil
	}
	for _, p := range nativePure {
		if pkg == p || strings.HasSuffix(p, "/") && strings.HasPrefix(pkg, p) {
			return []string{atlas.EffPure}
		}
	}
	return nil
}

// CarryCap returns ctx narrowed by the cap on from, if any: a trap set inside
// a guarded call keeps that call's cap when it fires later.
func CarryCap(from, ctx context.Context) context.Context {
	if c, ok := CapFrom(from); ok {
		ctx = WithCap(ctx, c)
		if v, ok := VouchFrom(from); ok {
			ctx = WithVouch(ctx, v)
		}
	}
	return ctx
}
