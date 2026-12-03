package broker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/broker/door"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/usageledger"
)

const usageReportTimeout = 2 * time.Second

type usageReporter struct {
	client usageledger.Client
	host   string
}

func configuredUsageReporter() usageReporter {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("BASHY_USAGE_REPORT")), "off") {
		return usageReporter{}
	}
	token := strings.TrimSpace(os.Getenv("BASHY_FLEET_TOKEN"))
	if token == "" {
		return usageReporter{}
	}
	pairedBase, host := fleet.PairedHostIdentity()
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("BASHY_CLOUDBOX_URL")), "/")
	if base == "" {
		base = pairedBase
	}
	if host == "" || base != pairedBase {
		host = thisHostName()
	}
	return usageReporter{client: usageledger.Client{BaseURL: base, Token: token}, host: host}
}

func (r usageReporter) enabled() bool {
	return r.client.BaseURL != "" && r.client.Token != ""
}

// ReportUsage replays closed hours on demand, allowing the ledger to
// recognize unchanged rows and accept corrections to previously sent hours.
func ReportUsage(ctx context.Context, side string) (usageledger.ReportResult, error) {
	reporter := configuredUsageReporter()
	if !reporter.enabled() {
		return usageledger.ReportResult{}, errors.New("usage reporting is disabled (requires a cloudbox base URL and BASHY_FLEET_TOKEN)")
	}
	dir, err := door.StateDir()
	if err != nil {
		return usageledger.ReportResult{}, err
	}
	path := filepath.Join(dir, "audit.jsonl")
	if side == usageledger.SideCaller {
		path, err = RemoteUsagePath()
		if err != nil {
			return usageledger.ReportResult{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, usageReportTimeout)
	defer cancel()
	return reporter.flush(ctx, filepath.Dir(dir), path, side, time.Now(), true)
}

func (r usageReporter) periodic(ctx context.Context, path string, now func() time.Time) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, usageReportTimeout)
		_, err := r.flush(attempt, filepath.Dir(filepath.Dir(path)), path, usageledger.SideOfferer, now(), false)
		cancel()
		if err != nil && ctx.Err() == nil && !errors.Is(err, lockfile.ErrHeld) {
			log.Printf("offer usage report: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Give a short-lived CLI process time to send the report before it exits. The
// result of the completed call is independent of reporting.
func flushRemoteUsage(path string) {
	ctx, cancel := context.WithTimeout(context.Background(), usageReportTimeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if reporter := configuredUsageReporter(); reporter.enabled() {
			_, _ = reporter.flush(ctx, filepath.Dir(path), path, usageledger.SideCaller, time.Now(), false)
		}
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (r usageReporter) flush(ctx context.Context, home, path, side string, now time.Time, replay bool) (usageledger.ReportResult, error) {
	result := usageledger.ReportResult{Schema: usageledger.ReportResultSchema}
	if side != usageledger.SideCaller && side != usageledger.SideOfferer {
		return result, fmt.Errorf("unknown usage reporting side %q", side)
	}
	dir := filepath.Join(home, "usage-ledger")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return result, err
	}
	cursor := filepath.Join(dir, side+".cursor")
	// Serialize the read, POST and cursor update across CLI and daemon processes.
	lock, err := lockfile.TryAcquire(cursor+".lock", lockfile.Holder{})
	if err != nil {
		return result, err
	}
	defer lock.Release()

	var after time.Time
	data, err := os.ReadFile(cursor)
	switch {
	case err == nil:
		after, err = time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
		if err != nil {
			return result, fmt.Errorf("read usage cursor: %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return result, err
	}

	start := after
	if replay {
		start = time.Time{}
	}
	entries, err := r.readEntries(ctx, path, side, start, now)
	if err != nil {
		return result, err
	}
	rows, last := usageledger.Aggregate(entries, start, now)
	// Bound the request size when catching up on a backlog. A retry after a
	// partial upload resends earlier batches idempotently.
	for len(rows) > 0 {
		batch := min(len(rows), 256)
		reported, err := r.client.Report(ctx, side, r.host, rows[:batch])
		if err != nil {
			return result, err
		}
		if reported.Schema != usageledger.ReportResultSchema || reported.Accepted+reported.Unchanged+reported.Corrected != batch {
			return result, errors.New("invalid usage report result")
		}
		result.Accepted += reported.Accepted
		result.Unchanged += reported.Unchanged
		result.Corrected += reported.Corrected
		rows = rows[batch:]
	}
	if last.After(after) {
		return result, saveUsageCursor(cursor, last)
	}
	return result, nil
}

func (r usageReporter) readEntries(ctx context.Context, path, side string, after, now time.Time) ([]usageledger.Entry, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var entries []usageledger.Entry
	for line := 1; scanner.Scan(); line++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data := bytes.TrimSpace(scanner.Bytes())
		if len(data) == 0 {
			continue
		}
		var rec struct {
			Time       time.Time `json:"time"`
			Host       string    `json:"host"`
			Principal  string    `json:"principal"`
			OfferClass string    `json:"offer_class"`
			OfferUsage
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			return nil, fmt.Errorf("read usage line %d: %w", line, err)
		}
		hour := rec.Time.UTC().Truncate(time.Hour)
		if rec.Tool == "" || !hour.After(after) || !usageledger.Closed(hour, now) {
			continue
		}
		if side == usageledger.SideOfferer {
			rec.Host, rec.Class = r.host, rec.OfferClass
		}
		entries = append(entries, usageledger.Entry{
			Time: rec.Time, Host: rec.Host, Tool: rec.Tool, OfferClass: rec.Class,
			Unit: rec.Unit, Digest: rec.Digest, Counterparty: rec.Principal, Units: rec.Units,
		})
	}
	return entries, scanner.Err()
}

func saveUsageCursor(path string, hour time.Time) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cursor-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintln(tmp, hour.UTC().Format(time.RFC3339))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
