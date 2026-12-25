// Package feedback captures redacted client defects in a local outbox.
package feedback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
)

const Schema = feedbackwire.Schema

type Record = feedbackwire.Record

func directory() (string, error) {
	home := os.Getenv("BASHY_HOME")
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(home, ".bashy")
	}
	return filepath.Join(home, "feedback"), nil
}

func enabled(dir string) bool {
	if strings.EqualFold(os.Getenv("BASHY_FEEDBACK"), "off") {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, "off"))
	return errors.Is(err, os.ErrNotExist)
}

func Enabled() bool {
	dir, err := directory()
	return err == nil && enabled(dir)
}

// Tests that exercise unrelated commands should only use an explicit outbox.
func usingRealOutboxInTest() bool {
	return os.Getenv("BASHY_HOME") == "" && strings.HasSuffix(strings.TrimSuffix(os.Args[0], ".exe"), ".test")
}

func clientVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Main.Version != "" && info.Main.Version != "(devel)" {
			return info.Main.Version
		}
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "(devel)"
}

// Capture attempts one local write without waiting for a competing writer.
// It runs inline so a short-lived CLI can persist a defect before it exits.
func Capture(stderr io.Writer, verb string, argv []string, code int, class, cause string) {
	if usingRealOutboxInTest() {
		return
	}
	dir, err := directory()
	if err != nil || !enabled(dir) {
		return
	}
	verb, flags, cause := Redact(verb, argv, cause)
	if verb == "" {
		return
	}
	now := time.Now().UTC()
	r := Record{
		Schema: Schema, Verb: verb, Flags: flags, Code: code, Class: class, Cause: cause,
		OS: runtime.GOOS, Arch: runtime.GOARCH, Version: clientVersion(),
		Count: 1, FirstSeen: now, LastSeen: now,
	}
	key := strconv.Itoa(code)
	if class != "" && (class != "exit" || code == 0) {
		key = class
	}
	// The flag names are part of the identity: the same tool refused for the
	// same flag is one report however many times it is tried, while two
	// different flags are two distinct wishes (todo 8b2f9be8755f). Without the
	// flags, one tool's every refused flag would collapse into a single report.
	sum := sha256.Sum256([]byte(verb + "\x00" + key + "\x00" + strings.Join(flags, " ") + "\x00" + r.Version))
	r.Signature = hex.EncodeToString(sum[:8])
	first, err := store(dir, r)
	if err != nil {
		// Filesystem errors may contain a private path.
		slog.Debug("feedback: could not write outbox record")
		return
	}
	// File the backlog item now, in this process, so a captured failure does
	// not wait for inbox delivery or a drain. Best effort and bounded: a
	// failure here never changes the command's exit status or output, and
	// the existing locks plus the .local marker make a concurrent repeat
	// harmless (issue.File tallies repeats by signature).
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := fileCapturedRecord(ctx, dir, r); err != nil {
			slog.Debug("feedback: could not file captured record locally", "error", err)
		}
	}()
	if first && stderr != nil {
		if _, err := fmt.Fprintln(stderr, "bashy: defect feedback recorded locally. To disable it, run bashy feedback off."); err != nil {
			slog.Debug("feedback: could not write first-record notice")
		}
	}
}

func store(dir string, r Record) (bool, error) {
	outbox := filepath.Join(dir, "outbox")
	if err := os.MkdirAll(outbox, 0o700); err != nil {
		return false, err
	}
	lock, err := lockfile.TryAcquire(filepath.Join(dir, "outbox.lock"), lockfile.Holder{})
	if err != nil {
		return false, err
	}
	defer lock.Release()
	if !enabled(dir) {
		return false, nil
	}
	path := filepath.Join(outbox, r.Signature+".json")
	old, err := readRecord(path)
	switch {
	case err == nil:
		old.Count++
		old.LastSeen = time.Now().UTC()
		r = old
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	if err := writeRecord(outbox, path, data); err != nil {
		return false, err
	}
	notice, err := os.OpenFile(filepath.Join(dir, "noticed"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, notice.Close()
}

func readRecord(path string) (Record, error) {
	var r Record
	// Only open regular files. A pipe in the outbox could hang a capture.
	info, err := os.Lstat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() || info.Size() > feedbackwire.MaxBody {
		return r, errors.New("invalid feedback record file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(data, &r)
}

func writeRecord(dir, path string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".feedback-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
