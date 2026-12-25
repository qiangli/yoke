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
	"strconv"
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
		// SweepTelemetry logs read errors to stderr itself and is gated to
		// at most once per hour; it is never on the command hot path.
		_ = SweepTelemetry(os.Stderr)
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
	frozen := filepath.Join(outbox, "pending")
	localErr := fileLocalRecords(ctx, dir, outbox, frozen)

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
		return localErr
	}

	var client Client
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
				return localErr
			}
			if err != nil || len(records) == 0 {
				return errors.Join(localErr, err)
			}
		}
		if !enabled(dir) {
			return localErr
		}
		localErr = errors.Join(localErr, fileLocalRecords(ctx, dir, outbox, frozen))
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
			// Local filing or routing failed: report it after the hub has
			// the batch, so a host whose router cannot run (for example no
			// source checkout at auto level) still reaches the hub. A repeat
			// of the same report routes again.
			return localErr
		}
	}
	return nil
}

func fileLocalRecords(ctx context.Context, dir, outbox, frozen string) error {
	var result error
	for _, location := range []string{frozen, outbox} {
		if !enabled(dir) {
			return result
		}
		entries, err := os.ReadDir(location)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return errors.Join(result, fmt.Errorf("list local feedback records: %w; fix: run bashy feedback status", err))
		}
		for _, entry := range entries {
			if !enabled(dir) {
				return result
			}
			if sig, ok := strings.CutSuffix(entry.Name(), ".local"); ok && feedbackwire.ValidSignature(sig) {
				if _, err := os.Stat(filepath.Join(location, sig+".json")); errors.Is(err, os.ErrNotExist) {
					if removeErr := os.Remove(filepath.Join(location, entry.Name())); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
						result = errors.Join(result, fmt.Errorf("remove stale local feedback marker: %w; fix: run bashy feedback status", removeErr))
					}
				}
				continue
			}
			sig, ok := recordFileSignature(entry.Name())
			if !ok {
				continue
			}
			record, err := readOutboxRecord(location, sig)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				result = errors.Join(result, fmt.Errorf("read local feedback record: %w; fix: run bashy feedback status", err))
				continue
			}
			marker := filepath.Join(location, sig+".local")
			marked, err := os.ReadFile(marker)
			if err == nil {
				count, parseErr := strconv.Atoi(strings.TrimSpace(string(marked)))
				if (location == frozen && string(marked) == "filed\n") || (parseErr == nil && count >= record.Count) {
					continue
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, fmt.Errorf("inspect local feedback marker: %w; fix: run bashy feedback status", err))
				continue
			}
			if err := fileLocal(ctx, record); err != nil {
				result = errors.Join(result, fmt.Errorf("file feedback %s locally: %w; fix: run bashy feedback request --kind bug --source feedback --signature %s %q", sig, err, sig, record.Verb))
			} else if err := writeRecord(location, marker, []byte(strconv.Itoa(record.Count)+"\n")); err != nil {
				result = errors.Join(result, fmt.Errorf("mark feedback %s filed locally: %w; fix: run bashy feedback status", sig, err))
			}
		}
	}
	return result
}

// fileCapturedRecord files one just-captured outbox record into the host
// store and marks it filed, mirroring the single-record step of
// fileLocalRecords. It is the immediate filing Capture runs so an item does
// not wait for drain; drain's marker check makes its later pass a no-op.
func fileCapturedRecord(ctx context.Context, dir string, record Record) error {
	if !enabled(dir) {
		return nil
	}
	outbox := filepath.Join(dir, "outbox")
	if rec, err := readOutboxRecord(outbox, record.Signature); err == nil {
		record = rec
	}
	marker := filepath.Join(outbox, record.Signature+".local")
	if marked, err := os.ReadFile(marker); err == nil {
		if string(marked) == "filed\n" {
			return nil
		}
		if count, err := strconv.Atoi(strings.TrimSpace(string(marked))); err == nil && count >= record.Count {
			return nil
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect local feedback marker: %w; fix: run bashy feedback status", err)
	}
	if err := fileLocal(ctx, record); err != nil {
		return fmt.Errorf("file feedback %s locally: %w; fix: run bashy feedback request --kind bug --source feedback --signature %s %q", record.Signature, err, record.Signature, record.Verb)
	}
	if err := writeRecord(outbox, marker, []byte(strconv.Itoa(record.Count)+"\n")); err != nil {
		return fmt.Errorf("mark feedback %s filed locally: %w; fix: run bashy feedback status", record.Signature, err)
	}
	return nil
}

func fileLocal(ctx context.Context, record Record) error {
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		return err
	}
	var labels []string
	kind := issue.KindBug
	switch record.Class {
	case "panic":
		kind = "runtime"
		fallthrough
	case "self-heal", "otel":
		labels = []string{issue.BashySourceLabel}
	}
	owner := reporter
	var snapshot string
	if len(labels) != 0 {
		owner = todo.DefaultOwner
		snapshot = record.LastSeen.UTC().Format(time.RFC3339Nano)
	}
	// A captured failure is about bashy on this host, never about the
	// repository the command happened to run in: it goes to the host store.
	// Filing it in that repository left every checkout, and the superproject
	// above it, with uncommitted records nobody made.
	store, _, err := todo.ResolveStore(owner, false, true, "")
	if err != nil {
		return err
	}
	// Keep the flag names in the report so the reader sees which flag was
	// refused, not only the tool and the error (todo 8b2f9be8755f).
	text := record.Verb
	if len(record.Flags) > 0 {
		text += " " + strings.Join(record.Flags, " ")
	}
	if record.Cause != "" {
		text += ": " + record.Cause
	}
	_, err = issue.File(ctx, store, issue.Issue{
		Source: "feedback", Kind: kind, Text: text, Reporter: reporter,
		Tier: "owner", Signature: record.Signature, Count: record.Count, Labels: labels, Snapshot: snapshot,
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
		marker := record.Signature + ".local"
		if err := os.Rename(filepath.Join(outbox, marker), filepath.Join(frozen, marker)); err != nil && !errors.Is(err, os.ErrNotExist) {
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
