package broker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

type offerReceipt struct {
	Until  time.Time
	Input  string
	Status int
	Header http.Header
	Body   []byte
}

// A zero status reserves the ID before any effect. Losing the process or the
// final write leaves an unknown outcome, never permission to repeat the call.
func (b *Broker) replayOffer(parent context.Context, w http.ResponseWriter, dir string, o OfferRecord, auth peerAuthorization, id string, args map[string]any, run func(http.ResponseWriter, context.Context) (bool, error)) {
	if !ValidPeerName(id) {
		http.Error(w, "invalid request ID. See bashy remote call --help", 400)
		return
	}
	key := hashCredential(auth.principal + "\x00" + auth.relation + "\x00" + o.Name + "\x00" + o.SSOSecret + "\x00" + id)
	raw, err := json.Marshal(args)
	if err != nil {
		http.Error(w, "invalid arguments. Check bashy remote call --help", 400)
		return
	}
	input := hashCredential(o.Digest + "\x00" + string(raw))
	dir = filepath.Join(dir, "requests", key[:2])
	unknown := func() { http.Error(w, "unknown", http.StatusServiceUnavailable) }
	if os.MkdirAll(dir, 0700) != nil {
		unknown()
		return
	}
	lock, err := lockfile.Acquire(filepath.Join(dir, "shard.lock"), lockfile.Holder{Intent: "remote call"})
	if err != nil {
		unknown()
		return
	}
	defer lock.Release()
	path := filepath.Join(dir, key)
	data, err := os.ReadFile(path)
	var rec offerReceipt
	if err == nil {
		if json.Unmarshal(data, &rec) != nil {
			unknown()
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		unknown()
		return
	}
	now := b.opts.Now()
	if now.Before(rec.Until) {
		if rec.Input != input {
			http.Error(w, "request ID already used with different input. Choose another --request-id", 409)
			return
		}
		if rec.Status == 0 {
			unknown()
			return
		}
	} else {
		rec = offerReceipt{Until: now.Add(24 * time.Hour), Input: input}
		save := func() bool {
			data, err := json.Marshal(rec)
			tmp := path + ".tmp"
			defer os.Remove(tmp)
			return err == nil && os.WriteFile(tmp, data, 0600) == nil && os.Rename(tmp, path) == nil
		}
		// Reclaim expired entries in this locked shard on the next write.
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				if len(entry.Name()) != len(key) || entry.Name() == key {
					continue
				}
				if info, err := entry.Info(); err == nil && info.ModTime().Add(24*time.Hour).Before(now) {
					_ = os.Remove(filepath.Join(dir, entry.Name()))
				}
			}
		}
		if !save() {
			unknown()
			return
		}
		capture := httptest.NewRecorder()
		// An ID belongs to the operation, not to the connection that began it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 30*time.Minute)
		defer cancel()
		ran, runErr := run(capture, ctx)
		if !ran {
			if os.Remove(path) != nil {
				unknown()
				return
			}
		} else if ctx.Err() != nil || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
			unknown()
			return
		}
		rec.Status, rec.Header, rec.Body = capture.Code, capture.Header(), capture.Body.Bytes()
		// Persist one opaque usage receipt with the result. Both the first
		// response and all retries carry the same measurement.
		if raw := rec.Header.Get(OfferUsageHeader); ran && raw != "" {
			var u measuredResponse
			if json.Unmarshal([]byte(raw), &u) != nil {
				unknown()
				return
			}
			u.Receipt = rand.Text()
			encoded, _ := json.Marshal(u)
			rec.Header.Set(OfferUsageHeader, string(encoded))
		}
		if ran && !save() {
			unknown()
			return
		}
	}
	for k, v := range rec.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.Status)
	_, _ = w.Write(rec.Body)
}
