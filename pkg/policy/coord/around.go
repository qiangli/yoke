package coord

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// claimsAroundEnv names, one per line, the child-scoped holds that a command was
// started under. Each mark opens with a secret of its hold, so that nobody can
// make one from what the ledger shows. Whether the hold is still there is for
// the ledger and the kernel lock to say.
const claimsAroundEnv = "BASHY_CLAIMS_AROUND"

const aroundPrefix = "within-" // folders in the ledger, one for each such hold

var aroundName = regexp.MustCompile("^" + aroundPrefix + "[0-9a-f]{64}$")

// around is the place where commands under a hold ask for it again. Each keeps
// a lock there while it works, and the hold ends after the last of them. A
// `bashy claim` that is killed holds no longer, inside as outside.
type around struct {
	ledger, dir, mark string
	lock              *lockfile.Lock
}

func aroundDir(ledger, mark string) string {
	return filepath.Join(ledger, fmt.Sprintf("%s%x", aroundPrefix, sha256.Sum256([]byte(mark))))
}

func aroundOwner(dir string) string { return filepath.Join(dir, "hold") }

func claimMark(c *Claim) string { return fmt.Sprintf("%d %d %s", c.PID, c.Epoch, c.key()) }

// openAround makes the place for c, a hold of this process.
func openAround(ledger string, c *Claim) (*around, error) {
	a := &around{ledger: ledger, mark: rand.Text() + " " + claimMark(c)}
	a.dir = aroundDir(ledger, a.mark)
	return a, withDirLock(ledger, func() (err error) {
		old, _ := os.ReadDir(ledger)
		for _, f := range old { // of holds that were killed
			if !f.IsDir() || !aroundName.MatchString(f.Name()) {
				continue
			}
			dir := filepath.Join(ledger, f.Name())
			if _, err := os.Stat(aroundOwner(dir)); err != nil {
				_ = os.Remove(dir) // only if nothing is in it
			} else if _, held := lockfile.Owner(aroundOwner(dir)); !held {
				_ = os.RemoveAll(dir)
			}
		}
		if err = os.Mkdir(a.dir, 0o700); err != nil {
			return err
		}
		a.lock, err = lockfile.TryAcquire(aroundOwner(a.dir), lockfile.Holder{Name: c.Holder.Name, PID: c.PID})
		return err
	})
}

// env is the environment of a command that runs under the hold.
func (a *around) env(env []string) []string {
	marks := a.mark
	for _, v := range env {
		if old, ok := strings.CutPrefix(v, claimsAroundEnv+"="); ok && old != "" {
			marks = old + "\n" + a.mark
		}
	}
	return append(env[:len(env):len(env)], claimsAroundEnv+"="+marks)
}

// close waits for the commands that asked for the hold again and still work,
// and lets nobody else join. After it the hold may end.
func (a *around) close(ctx context.Context, log io.Writer, name string) error {
	for told := false; ; told = true {
		busy := false
		err := withDirLock(a.ledger, func() error {
			files, err := os.ReadDir(a.dir)
			if err != nil {
				return err
			}
			for _, f := range files {
				path := filepath.Join(a.dir, f.Name())
				if path == aroundOwner(a.dir) {
					continue
				}
				if _, held := lockfile.Owner(path); held {
					busy = true
				}
			}
			if busy && ctx.Err() == nil {
				return nil
			}
			busy = false
			_ = a.lock.Release() // some systems do not remove an open file
			return os.RemoveAll(a.dir)
		})
		if err != nil || !busy {
			return err
		}
		if !told {
			fmt.Fprintf(log, "claim: %s is still held: a command that was started under it works on\n", name)
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// HeldAround reports whether this process was started, directly or through
// others, by a command that holds ref for the same holder at this moment. To
// ask for ref once more would be to wait for oneself. The hold then lasts at
// least until done is called.
func HeldAround(ref Ref, holder principal.Ref) (done func(), held bool) {
	return (Request{Ref: ref, Holder: holder}).Prepare().HeldAround()
}

// HeldAround checks a prepared request against inherited holds.
func (r Request) HeldAround() (done func(), held bool) {
	marks := os.Getenv(claimsAroundEnv)
	if marks == "" {
		return nil, false
	}
	s := store{DefaultDir()}
	ref, holder := r.Ref, r.Holder
	b, ok := s.backend(ref.Kind).(fileBackend)
	if !ok {
		return nil, false
	}
	var mine *lockfile.Lock
	err := withDirLock(s.dir, func() error {
		if _, err := readQueue(s.dir); err != nil {
			return err // the caller goes the usual way and is told
		}
		claims, err := r.lookup(b)
		if err != nil {
			return err
		}
		for _, c := range claims {
			if c.Mode != ModeAttached || c.PID <= 0 || !sameHolder(c.Holder, holder) {
				continue
			}
			owner, locked := lockfile.Owner(keyedLockPath(s.dir, c.Address()))
			if !locked || owner.PID != c.PID || !room.PidAlive(c.PID) {
				continue
			}
			for _, mark := range strings.Split(marks, "\n") {
				if secret, of, _ := strings.Cut(mark, " "); secret == "" || of != claimMark(c) {
					continue
				}
				dir := aroundDir(s.dir, mark)
				if o, open := lockfile.Owner(aroundOwner(dir)); !open || o.PID != c.PID {
					continue
				}
				mine, err = lockfile.TryAcquire(filepath.Join(dir, rand.Text()), lockfile.Holder{Name: holder.Name, PID: os.Getpid()})
				return err
			}
		}
		return nil
	})
	if err != nil || mine == nil {
		return nil, false
	}
	return func() { _ = mine.Release() }, true
}

// HoldFor takes a claim for this process and what it starts, as `bashy claim REF --
// COMMAND` does for a command: what asks for it again under env, one entry for
// the environment, has it at once. The claim ends with release, which waits for
// those, or with this process.
func HoldFor(ctx context.Context, req Request) (env string, release func(log io.Writer) error, err error) {
	req.Mode = ModeAttached
	g, lock, err := AcquireAttachedRef(ctx, req)
	if err != nil {
		return "", nil, err
	}
	within, err := openAround(DefaultDir(), g.Claim)
	if err != nil {
		return "", nil, errors.Join(err, ReleaseAttached(DefaultDir(), g.Claim, lock))
	}
	marks := within.env([]string{claimsAroundEnv + "=" + os.Getenv(claimsAroundEnv)})
	return marks[len(marks)-1], func(log io.Writer) error {
		return errors.Join(within.close(context.WithoutCancel(ctx), log, shown(g.Claim)), ReleaseAttached(DefaultDir(), g.Claim, lock))
	}, nil
}
