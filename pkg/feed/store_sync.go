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
// be read is an error, and then nothing is tried until a person's check
// succeeds and removes it.
func loadSyncState(path string) (st syncState, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &st)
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

// syncStore runs fetch for remote if no other fetch is running on this
// computer and its host is not waiting. base is the store's cache directory.
// A nil error with no fetch means another process is fetching now.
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
	path, key := stateFile(dir, remote), storeKey(remote)
	lock, err := lockFetch(dir)
	if errors.Is(err, lockfile.ErrHeld) {
		if st := readSyncState(path); st.Failed && st.Store == key {
			return notSynced(err)
		}
		return nil
	}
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
	// Reserve the try first, so that a killed process counts too.
	st := syncState{Failures: prior.Failures + 1, Store: key, Failed: prior.Failed && prior.Store == key}
	st.Next = syncNow().Add(syncDelay(st.Failures))
	if err := writeSyncState(path, st); err != nil {
		return notSynced(err)
	}
	ctx, cancel := context.WithTimeout(ctx, StoreFetchTimeout)
	defer cancel()
	if err := fetch(ctx); err != nil {
		st.Next, st.Failed = syncNow().Add(syncDelay(st.Failures)), true
		_ = writeSyncState(path, st) // the reservation already delays
		return notSynced(err)
	}
	markStoreRefreshed(base)
	if prior.Failures > 0 && prior.Store != key {
		// Another store of this host failed last. The host may be tried now,
		// but that store keeps its count, or it would never wait longer.
		prior.Next = time.Time{}
		_ = writeSyncState(path, prior)
	} else {
		_ = os.Remove(path)
	}
	return nil
}

// BeginDirectFetch guards an explicit check of remote, such as bashy profile
// storage verify. A person gets one try whatever the delay; an agent does not
// pass it. done(true) clears the host's delay.
func BeginDirectFetch(ctx context.Context, remote string, agent bool) (context.Context, func(ok bool), error) {
	dir, err := syncDir()
	if err != nil {
		return ctx, nil, fmt.Errorf("git-store-sync: %w", err)
	}
	lock, err := lockFetch(dir)
	if err != nil {
		return ctx, nil, fmt.Errorf("git-store-sync: another store fetch is running (%w); try again when it ends", err)
	}
	path := stateFile(dir, remote)
	if st, err := loadSyncState(path); agent && (err != nil || syncNow().Before(st.Next)) {
		_ = lock.Release()
		return ctx, nil, fmt.Errorf("git-store-sync: this host is waiting until %s after a failed fetch; only a person can try sooner", st.Next.Format(time.RFC3339))
	}
	ctx, restore := guardSignals(ctx)
	return ctx, func(ok bool) {
		if ok {
			_ = os.Remove(path)
		}
		_ = lock.Release()
		restore()
	}, nil
}
