package feedback

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

const (
	initialBackoff = time.Second
	maxBackoff     = time.Hour
	drainTimeout   = 15 * time.Second
)

// Client sends feedback to the account's hub using its existing bearer.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func (c Client) send(ctx context.Context, batch feedbackwire.Batch) error {
	body, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+feedbackwire.PostPath, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid feedback hub URL")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	// A redirect must never forward the outbox to another endpoint.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("feedback hub request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("feedback hub returned HTTP %d", resp.StatusCode)
	}
	var receipt struct {
		Accepted *int `json:"accepted"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4096))
	if err := dec.Decode(&receipt); err != nil || receipt.Accepted == nil ||
		*receipt.Accepted < 0 || *receipt.Accepted > len(batch.Records) {
		return errors.New("invalid feedback hub receipt")
	}
	// The hub validates the whole batch before accepting it. A successful
	// reply can report fewer new records when a previous attempt reached it.
	return nil
}

// Drain sends pending records until the outbox is empty or an attempt fails.
// A subsequent call retries after the persisted backoff.
func Drain(ctx context.Context, client Client) error {
	dir, err := directory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, drainTimeout)
	defer cancel()
	return drain(ctx, dir, func() Client { return client })
}

// DrainInBackground opportunistically sends feedback during an existing
// network operation. It resolves credentials only when a batch can be sent.
func DrainInBackground(ctx context.Context, resolve func() Client) {
	if usingRealOutboxInTest() {
		return
	}
	dir, err := directory()
	if err != nil {
		slog.ErrorContext(ctx, "feedback: could not resolve outbox directory; fix: run bashy feedback status")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
		defer cancel()
		if err := drain(ctx, dir, resolve); err != nil {
			// Filesystem errors can include private paths.
			var pathErr *os.PathError
			var linkErr *os.LinkError
			if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
				slog.ErrorContext(ctx, "feedback: outbox operation failed; fix: run bashy feedback status")
				return
			}
			slog.ErrorContext(ctx, "feedback: drain failed; fix: run bashy feedback status", "error", err)
		}
	}()
}

type retryState struct {
	After time.Time
	Delay time.Duration
}

func drain(ctx context.Context, dir string, resolve func() Client) error {
	if !enabled(dir) {
		return nil
	}
	outbox := filepath.Join(dir, "outbox")
	if _, err := os.Stat(outbox); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	// Keep network I/O outside the capture lock. Only one process may
	// freeze, send or acknowledge records at a time.
	lock, err := lockfile.TryAcquire(filepath.Join(dir, "drain.lock"), lockfile.Holder{})
	if errors.Is(err, lockfile.ErrHeld) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()

	retryPath := filepath.Join(dir, "retry.json")
	var retry retryState
	if data, err := os.ReadFile(retryPath); err == nil {
		if err := json.Unmarshal(data, &retry); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if time.Now().Before(retry.After) {
		return nil
	}

	var client Client
	frozen := filepath.Join(outbox, "pending")
	sent := filepath.Join(dir, "sent")
	for enabled(dir) {
		if err := ctx.Err(); err != nil {
			return err
		}
		records, err := list(frozen)
		if err != nil {
			return err
		}
		if len(records) == 0 {
			records, err = freezeBatch(dir, outbox, frozen)
			if errors.Is(err, lockfile.ErrHeld) {
				return nil
			}
			if err != nil || len(records) == 0 {
				return err
			}
		}
		if !enabled(dir) {
			return nil
		}
		var localErr error
		for _, record := range records {
			if !enabled(dir) {
				return localErr
			}
			marker := filepath.Join(frozen, record.Signature+".local")
			if _, err := os.Stat(marker); err == nil {
				continue
			} else if !errors.Is(err, os.ErrNotExist) {
				localErr = errors.Join(localErr, fmt.Errorf("inspect local feedback marker: %w; fix: run bashy feedback status", err))
				continue
			}
			if err := fileLocal(ctx, record); err != nil {
				localErr = errors.Join(localErr, fmt.Errorf("file feedback %s locally: %w; fix: run bashy feedback request --kind bug --source feedback --signature %s %q", record.Signature, err, record.Signature, record.Verb))
			} else if err := writeRecord(frozen, marker, []byte("filed\n")); err != nil {
				localErr = errors.Join(localErr, fmt.Errorf("mark feedback %s filed locally: %w; fix: run bashy feedback status", record.Signature, err))
			}
		}
		if client.Token == "" {
			client = resolve()
			if client.Token == "" || client.BaseURL == "" {
				return localErr
			}
		}
		if !enabled(dir) {
			return localErr
		}
		if err := client.send(ctx, feedbackwire.Batch{Records: records}); err != nil {
			delay := min(maxBackoff, max(initialBackoff, retry.Delay*2))
			data, _ := json.Marshal(retryState{After: time.Now().Add(delay), Delay: delay})
			return errors.Join(localErr, err, writeRecord(dir, retryPath, data))
		}
		if err := os.MkdirAll(sent, 0o700); err != nil {
			return err
		}
		for _, record := range records {
			name := fmt.Sprintf("%s-%d.json", record.Signature, record.LastSeen.UnixNano())
			if err := os.Rename(filepath.Join(frozen, record.Signature+".json"), filepath.Join(sent, name)); err != nil {
				return err
			}
			if err := os.Remove(filepath.Join(frozen, record.Signature+".local")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if retry.Delay != 0 {
			if err := os.Remove(retryPath); err != nil {
				return err
			}
			retry = retryState{}
		}
		if localErr != nil {
			return localErr
		}
	}
	return nil
}

func fileLocal(ctx context.Context, record Record) error {
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		return err
	}
	store, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		return err
	}
	text := record.Verb
	if record.Cause != "" {
		text += ": " + record.Cause
	}
	_, err = issue.File(ctx, store, issue.Issue{
		Source: "feedback", Kind: issue.KindBug, Text: text, Reporter: reporter,
		Tier: "owner", Signature: record.Signature, Count: record.Count,
	})
	return err
}

// freezeBatch moves one batch into the pending directory before sending.
// Captures of the same signature can then accumulate in a fresh record even
// if the hub accepts this batch and the acknowledgement gets lost.
func freezeBatch(dir, outbox, frozen string) ([]Record, error) {
	lock, err := lockfile.TryAcquire(filepath.Join(dir, "outbox.lock"), lockfile.Holder{})
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if !enabled(dir) {
		return nil, nil
	}
	entries, err := os.ReadDir(outbox)
	if err != nil {
		return nil, err
	}
	var batch []Record
	size := len(`{"records":[]}`)
	for _, entry := range entries {
		sig, ok := recordFileSignature(entry.Name())
		if !ok {
			continue
		}
		record, err := readOutboxRecord(outbox, sig)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(record)
		if err != nil {
			return nil, err
		}
		size += len(encoded)
		if len(batch) > 0 {
			size++ // comma
		}
		if size > feedbackwire.MaxBody {
			if len(batch) == 0 {
				return nil, errors.New("feedback record exceeds batch size")
			}
			break
		}
		batch = append(batch, record)
		if len(batch) == feedbackwire.MaxRecords {
			break
		}
	}
	if len(batch) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(frozen, 0o700); err != nil {
		return nil, err
	}
	for _, record := range batch {
		name := record.Signature + ".json"
		if err := os.Rename(filepath.Join(outbox, name), filepath.Join(frozen, name)); err != nil {
			return nil, err
		}
	}
	return batch, nil
}

func hasRecord(entries []os.DirEntry) bool {
	for _, entry := range entries {
		if _, ok := recordFileSignature(entry.Name()); ok {
			return true
		}
	}
	return false
}
