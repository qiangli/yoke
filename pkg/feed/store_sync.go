package feed

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

// A fetch can start a credential helper, and a helper can open a password or
// folder window. So a computer runs one shared-store fetch at a time, and a
// failed one delays the next try of the same credential source (the remote's
// host). Readers use the saved copy meanwhile.

// StoreFetchTimeout bounds one fetch, its helpers included. It stays under the
// one-minute limit of the callers that run a read.
var StoreFetchTimeout = 30 * time.Second

var syncNow = time.Now

// A post waits this long for another process's fetch or post to end.
var sendLockWait = 10 * time.Second

var syncDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// NotSyncedError reports a store read from its saved copy because it could not
// be refreshed. Its text is one line and carries no output of git or a helper.
type NotSyncedError struct {
	Remote   string
	LastGood time.Time // zero: never fetched
	cause    error
}

func (e *NotSyncedError) Unwrap() error { return e.cause }

func (e *NotSyncedError) Error() string {
	last := "never"
	if !e.LastGood.IsZero() {
		last = e.LastGood.Format(time.RFC3339)
	}
	remote := withoutUser(e.Remote)
	return fmt.Sprintf("[hub-storage-unreachable] git-store-pull: store %s is not in sync, last good fetch %s; a person can try again with %s",
		shellQuote(remote), last, gitstore.VerifyCommand(remote))
}

func withoutUser(remote string) string {
	if u, err := url.Parse(remote); err == nil && u.User != nil {
		u.User = nil
		return u.String()
	}
	return remote
}

var scpRemote = regexp.MustCompile(`^(?:[^/\\@]+@)?([^/\\:@]{2,}):`)

// credentialSource is the host of a remote; a local path is its own source.
func credentialSource(remote string) string {
	if u, err := url.Parse(remote); err == nil && u.Host != "" {
		return normalHost(u.Hostname())
	}
	if m := scpRemote.FindStringSubmatch(remote); m != nil && !strings.Contains(remote, "://") {
		return normalHost(m[1])
	}
	return remote
}

func normalHost(host string) string { return strings.ToLower(strings.TrimSuffix(host, ".")) }

// syncDir holds the computer's lock and delays. It ignores BASHY_HOME: agents
// with their own data directories still share the account's password store.
func syncDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".bashy", "git-sync")
	return dir, os.MkdirAll(dir, 0o700)
}

func stateFile(dir, remote string) string {
	return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(credentialSource(remote)))))
}

type syncState struct {
	Failures int       `json:"failures"`
	Next     time.Time `json:"next"`
	Store    string    `json:"store"`  // the store of the last try
	Failed   bool      `json:"failed"` // that store's last finished try failed
}

// loadSyncState reads a host's delay. No file is no delay; a file that cannot
// be read, or holds no try, is an error, and then nothing is tried until a
// person's check succeeds and removes it.
func loadSyncState(path string) (st syncState, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err == nil && st.Failures < 1 {
		err = errors.New("no try is recorded in it")
	}
	if err != nil {
		return syncState{}, fmt.Errorf("git-store-sync: unreadable delay state: %w", err)
	}
	return st, nil
}

// readSyncState is loadSyncState where an unreadable state only hides a line.
func readSyncState(path string) syncState {
	st, _ := loadSyncState(path)
	return st
}

func writeSyncState(path string, st syncState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func syncDelay(failures int) time.Duration {
	return syncDelays[max(0, min(failures, len(syncDelays))-1)]
}

func storeKey(remote string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(remote))) }

func lockFetch(dir string) (*lockfile.Lock, error) {
	return lockfile.TryAcquire(filepath.Join(dir, "fetch.lock"), lockfile.Holder{Intent: "fetch a shared Git store"})
}

// hostTry is one try of a host, reserved on disk. The caller holds the lock.
type hostTry struct {
	path  string
	prior syncState
	st    syncState
}

// reserveTry counts the try before it starts, so that a killed process counts
// too.
func reserveTry(path, remote string, prior syncState) (*hostTry, error) {
	key := storeKey(remote)
	st := syncState{Failures: prior.Failures + 1, Store: key, Failed: prior.Failed && prior.Store == key}
	st.Next = syncNow().Add(syncDelay(st.Failures))
	return &hostTry{path: path, prior: prior, st: st}, writeSyncState(path, st)
}

func (t *hostTry) done(ok bool) {
	switch {
	case !ok:
		t.st.Next, t.st.Failed = syncNow().Add(syncDelay(t.st.Failures)), true
		_ = writeSyncState(t.path, t.st) // the reservation already delays
	case t.prior.Failures > 0 && t.prior.Store != t.st.Store:
		// Another store of this host failed last. The host may be tried now,
		// but that store keeps its count, or it would never wait longer.
		t.prior.Next = time.Time{}
		_ = writeSyncState(t.path, t.prior)
	default:
		_ = os.Remove(t.path)
	}
}

// release gives back a try that never reached the host.
func (t *hostTry) release() {
	if t.prior.Failures == 0 {
		_ = os.Remove(t.path)
		return
	}
	_ = writeSyncState(t.path, t.prior)
}

// syncStore runs fetch for remote if no other fetch is running on this
// computer and its host is not waiting. base is the store's cache directory.
// Every fetch that does not happen or fails is a NotSyncedError.
func syncStore(ctx context.Context, remote, base string, fetch func(context.Context) error) error {
	notSynced := func(cause error) error {
		e := &NotSyncedError{Remote: remote, cause: cause}
		if info, err := os.Stat(filepath.Join(base, "refreshed")); err == nil {
			e.LastGood = info.ModTime()
		}
		return e
	}
	dir, err := syncDir()
	if err != nil {
		return notSynced(err)
	}
	path := stateFile(dir, remote)
	lock, err := lockFetch(dir)
	if err != nil {
		return notSynced(err)
	}
	ctx, restore := guardSignals(ctx)
	defer restore() // after the lock is released
	defer lock.Release()

	prior, err := loadSyncState(path)
	if err != nil {
		return notSynced(err)
	}
	if syncNow().Before(prior.Next) {
		return notSynced(errors.New("waiting before the next try"))
	}
	try, err := reserveTry(path, remote, prior)
	if err != nil {
		return notSynced(err)
	}
	ctx, cancel := context.WithTimeout(ctx, StoreFetchTimeout)
	defer cancel()
	if err := fetch(ctx); err != nil {
		try.done(false)
		return notSynced(err)
	}
	markStoreRefreshed(base)
	try.done(true)
	return nil
}

// heldPost reports a post that was not tried. It names the command that tries
// the store again; the post is then sent again by its sender.
func heldPost(remote, why string, cause error) error {
	remote = withoutUser(remote)
	err := fmt.Errorf("[hub-storage-unreachable] git-store-push: the message was not sent to store %s: %s; a person can try the store again with %s, then send again",
		shellQuote(remote), why, gitstore.VerifyCommand(remote))
	if cause != nil {
		err = fmt.Errorf("%w (%w)", err, cause)
	}
	return err
}

// syncSend runs one post under the computer's lock and the host's delay. send
// reports whether it asked the host anything and whether the host answered the
// last request.
func syncSend(ctx context.Context, remote string, send func(context.Context) (asked, answered bool, err error)) error {
	dir, err := syncDir()
	if err != nil {
		return heldPost(remote, "the delay state is not available", err)
	}
	var lock *lockfile.Lock
	for deadline := time.Now().Add(sendLockWait); ; {
		lock, err = lockFetch(dir)
		if !errors.Is(err, lockfile.ErrHeld) || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return heldPost(remote, "another store fetch is running", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if errors.Is(err, lockfile.ErrHeld) {
		return heldPost(remote, "another store fetch is running", err)
	}
	if err != nil {
		return heldPost(remote, "the fetch lock is not available", err)
	}
	ctx, restore := guardSignals(ctx)
	defer restore() // after the lock is released
	defer lock.Release()

	path := stateFile(dir, remote)
	prior, err := loadSyncState(path)
	if err != nil {
		return heldPost(remote, "the delay state cannot be read", err)
	}
	if syncNow().Before(prior.Next) {
		return heldPost(remote, "its host is waiting until "+prior.Next.Format(time.RFC3339)+" after a failed try", nil)
	}
	try, err := reserveTry(path, remote, prior)
	if err != nil {
		return heldPost(remote, "the try cannot be recorded", err)
	}
	ctx, cancel := context.WithTimeout(ctx, StoreFetchTimeout)
	defer cancel()
	asked, answered, err := send(ctx)
	if asked {
		try.done(answered)
	} else {
		try.release()
	}
	return err
}

// BeginDirectFetch guards an explicit check or setup of remote, such as bashy
// profile storage verify or set. The try is reserved before it starts. With
// waits the caller does not pass the host's delay: every agent, and a person's
// setup. Without it, a person's deliberate check gets one try whatever the
// delay. done records the result: asked is false when the check ended before
// git ran, which counts as no try.
func BeginDirectFetch(ctx context.Context, remote string, waits bool) (context.Context, func(asked, answered bool), error) {
	dir, err := syncDir()
	if err != nil {
		return ctx, nil, fmt.Errorf("git-store-sync: %w", err)
	}
	lock, err := lockFetch(dir)
	if err != nil {
		return ctx, nil, fmt.Errorf("git-store-sync: another store fetch is running (%w); try again when it ends", err)
	}
	path := stateFile(dir, remote)
	prior, err := loadSyncState(path)
	if waits && (err != nil || syncNow().Before(prior.Next)) {
		_ = lock.Release()
		until := "it is repaired"
		if err == nil {
			until = prior.Next.Format(time.RFC3339)
		}
		return ctx, nil, fmt.Errorf("git-store-sync: this host is waiting until %s after a failed fetch; only a person can try sooner, with %s", until, gitstore.VerifyCommand(withoutUser(remote)))
	}
	try, err := reserveTry(path, remote, prior)
	if err != nil && waits {
		_ = lock.Release()
		return ctx, nil, fmt.Errorf("git-store-sync: the try cannot be recorded: %w", err)
	}
	ctx, restore := guardSignals(ctx)
	return ctx, func(asked, answered bool) {
		if asked {
			try.done(answered)
		} else {
			try.release()
		}
		_ = lock.Release()
		restore()
	}, nil
}
