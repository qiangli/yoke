package weave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrHubLacksRequestWait reports that the hub does not implement the
// host-scoped outpost request endpoint, so the caller keeps legacy behaviour.
var ErrHubLacksRequestWait = errors.New("hub lacks outpost request wait")

// DrainOptions configures one DrainGatewayRequests pass.
type DrainOptions struct {
	HubURL   string
	Token    string
	StateDir string
	Workdir  string
	Limit    int
}

// DrainReport summarizes one DrainGatewayRequests pass.
type DrainReport struct {
	Fetched       int `json:"fetched"`
	Started       int `json:"started"`
	Ran           int `json:"ran"`
	Completed     int `json:"completed"`
	Failed        int `json:"failed"`
	NeedsApproval int `json:"needs_approval"`
	Skipped       int `json:"skipped"`
}

// outpostGatewayRequest is one queued request as the hub's host-scoped fetch
// returns it: the original directive task event, unchanged. The drain hands
// that event to the same apply path weave conduct uses, so host, authenticity,
// admission (owner vs member) and approval checks all still run here; the hub
// is an untrusted relay for anything that executes on this machine.
type outpostGatewayRequest struct {
	TaskID string `json:"task_id"`
	Event  Event  `json:"event"`
}

type gatewayRequestFetcher func(context.Context, int) ([]outpostGatewayRequest, error)

// DrainGatewayRequests flushes the outbox, then fetches and runs this host's
// queued gateway requests until the hub queue is empty or ctx ends. It never
// lists every task: results are posted through the existing task events.
func DrainGatewayRequests(ctx context.Context, opts DrainOptions) (DrainReport, error) {
	if strings.TrimSpace(opts.HubURL) == "" {
		return DrainReport{}, errors.New("HubURL is required")
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		var err error
		stateDir, err = gatewayStateDir()
		if err != nil {
			return DrainReport{}, err
		}
	}
	workdir := opts.Workdir
	if workdir == "" {
		var err error
		workdir, err = os.Getwd()
		if err != nil {
			return DrainReport{}, err
		}
	}
	client := NewHTTPSessionClient(opts.HubURL, opts.Token)
	g := newGatewayConductor(client, stateDir)
	g.workdir = workdir
	fetch := func(ctx context.Context, limit int) ([]outpostGatewayRequest, error) {
		return fetchOutpostRequests(ctx, client, limit)
	}
	return drainGatewayRequests(ctx, opts, g, fetch)
}

func fetchOutpostRequests(ctx context.Context, client *httpSessionClient, limit int) ([]outpostGatewayRequest, error) {
	return fetchRequestBatch(ctx, client, "/api/v1/outpost/requests?limit="+strconv.Itoa(limit))
}
func fetchRequestBatch(ctx context.Context, client *httpSessionClient, path string) ([]outpostGatewayRequest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+client.Token)
	hc := client.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: GET %s: %s", ErrHubLacksRequestWait, path, resp.Status)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, mapCloudboxError(resp.Status, body)
	}
	var out struct {
		Requests []outpostGatewayRequest `json:"requests"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("outpost requests parse: %w", err)
	}
	return out.Requests, nil
}

func drainGatewayRequests(ctx context.Context, opts DrainOptions, g *gatewayConductor, fetch gatewayRequestFetcher) (DrainReport, error) {
	var report DrainReport
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	if err := g.flushOutbox(ctx); err != nil && ctx.Err() == nil {
		// Keep draining: a later flush in this pass may succeed, and a
		// pending result must not hide queued work. The final flush below
		// reports a still-failing outbox.
		_ = err
	}
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	// One request that fails must not keep the others from running.
	var failed []error
	seen := map[string]bool{}
	counted := map[string]bool{}
	for {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		reqs, err := fetch(ctx, limit)
		if err != nil {
			if errors.Is(err, ErrHubLacksRequestWait) {
				return report, err
			}
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			return report, err
		}
		if len(reqs) == 0 {
			// A still-failing result post stays pending in the outbox for
			// the next drain; it is not a drain failure. An unanswered
			// acknowledgement is: its request waits for the next try.
			return report, errors.Join(append(failed, g.flushOutbox(ctx))...)
		}
		report.Fetched += len(reqs)
		startedThisBatch := 0
		var batchKeys []string
		for _, req := range reqs {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			var d gatewayDirective
			if err := json.Unmarshal(req.Event.Detail, &d); err != nil || d.IdempotencyKey == "" || req.TaskID == "" {
				report.Skipped++
				continue
			}
			// The hub sends only its own directives here. Check that too, and
			// before the key counts as seen: a request without the gateway's
			// stamp must not stand in for the genuine one.
			if !gatewayStamped(req.Event) {
				report.Skipped++
				continue
			}
			key := d.IdempotencyKey
			if seen[key] {
				report.Skipped++
				continue
			}
			seen[key] = true
			path := gatewayRecordPath(g.dir, key)
			_, statErr := os.Stat(path)
			existed := statErr == nil
			if err := g.apply(ctx, req.TaskID, req.Event); err != nil {
				if ctx.Err() != nil {
					return report, ctx.Err()
				}
				failed = append(failed, fmt.Errorf("request %s: %w", req.TaskID, err))
				report.Skipped++
				continue
			}
			if (d.Args.Tool == "today_chat" || d.Args.Tool == "today_answer") && d.Host == sessionHostName() && d.TaskID == req.TaskID {
				report.Ran++
				continue
			}
			r, rerr := readGatewayRecord(path)
			if rerr != nil {
				// apply ignored it: another host, or a directive that fails
				// the authenticity checks. Nothing runs.
				report.Skipped++
				continue
			}
			batchKeys = append(batchKeys, key)
			if !existed && r.Result == nil {
				startedThisBatch++
				report.Started++
				report.Ran++
			} else {
				report.Skipped++
			}
		}
		// Wait for this batch to reach a terminal state (or needs-approval,
		// whose waiter keeps running) before fetching again, so a repeated
		// fetch cannot race an in-flight execution.
		settleErr := waitGatewayBatch(ctx, g, batchKeys, &report, counted)
		if settleErr != nil {
			return report, settleErr
		}
		if startedThisBatch == 0 {
			// Every request in this batch was already claimed (or has a
			// stored outcome): fetching again would spin on the same keys.
			return report, errors.Join(append(failed, g.flushOutbox(ctx))...)
		}
	}
}

// waitGatewayBatch polls records until each is terminal or needs-approval.
func waitGatewayBatch(ctx context.Context, g *gatewayConductor, keys []string, report *DrainReport, counted map[string]bool) error {
	for {
		pending := false
		for _, key := range keys {
			r, err := readGatewayRecord(gatewayRecordPath(g.dir, key))
			if err != nil {
				pending = true
				continue
			}
			switch r.State {
			case "done":
				if !counted[key] {
					counted[key] = true
					report.Completed++
				}
			case "failed":
				if !counted[key] {
					counted[key] = true
					report.Failed++
				}
			case "cancelled":
				if !counted[key] {
					counted[key] = true
				}
			case "needs-approval":
				if !counted[key] {
					counted[key] = true
					report.NeedsApproval++
				}
				// Settled for this drain: awaitApproval keeps waiting in
				// its goroutine and will run or deny on settlement.
			default:
				if r.Result != nil {
					if !counted[key] {
						counted[key] = true
						if r.State == "failed" {
							report.Failed++
						} else {
							report.Completed++
						}
					}
				} else {
					pending = true
				}
			}
		}
		if !pending {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
