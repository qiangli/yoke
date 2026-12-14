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

	"github.com/qiangli/yoke/pkg/atlas"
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

type outpostGatewayRequest struct {
	TaskID         string          `json:"task_id"`
	Verb           string          `json:"verb"`
	Args           json.RawMessage `json:"args"`
	IdempotencyKey string          `json:"idempotency_key"`
	Created        string          `json:"created"`
	Caller         string          `json:"caller,omitempty"`
	Host           string          `json:"host,omitempty"`
}

func (r outpostGatewayRequest) directive() (gatewayDirective, error) {
	d := gatewayDirective{Verb: r.Verb, TaskID: r.TaskID, IdempotencyKey: r.IdempotencyKey, Caller: r.Caller, Host: r.Host}
	if d.Host == "" {
		d.Host = sessionHostName()
	}
	if len(r.Args) > 0 && string(r.Args) != "null" {
		if err := json.Unmarshal(r.Args, &d.Args); err != nil {
			// Tolerate args that carry the full directive argument object
			// under an extra layer by trying the directive itself.
			var alt gatewayDirective
			if err2 := json.Unmarshal(r.Args, &alt); err2 != nil {
				return d, err
			}
			d.Args = alt.Args
			if d.Caller == "" {
				d.Caller = alt.Caller
			}
		}
	}
	d.member = d.Caller
	return d, nil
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
	path := "/api/v1/outpost/requests?limit=" + strconv.Itoa(limit)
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
			// the next drain; it is not a drain failure.
			_ = g.flushOutbox(ctx)
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			return report, nil
		}
		report.Fetched += len(reqs)
		startedThisBatch := 0
		var batchKeys []string
		for _, req := range reqs {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			key := req.IdempotencyKey
			if key != "" && seen[key] {
				report.Skipped++
				continue
			}
			if key != "" {
				seen[key] = true
			}
			d, err := req.directive()
			if err != nil {
				return report, err
			}
			if d.TaskID == "" || d.IdempotencyKey == "" {
				report.Skipped++
				continue
			}
			started, err := g.applyOutpost(ctx, d)
			if err != nil {
				if ctx.Err() != nil {
					return report, ctx.Err()
				}
				return report, err
			}
			batchKeys = append(batchKeys, d.IdempotencyKey)
			if started {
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
			_ = g.flushOutbox(ctx)
			return report, ctx.Err()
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

// applyOutpost runs one hub-fetched request through the conductor path. The
// hub pairing token already scopes the queue to this host, so admission and
// event-authenticity checks from the task feed do not apply; approval gating,
// atlas effects, outbox records and result events are the conductor's own.
func (g *gatewayConductor) applyOutpost(ctx context.Context, d gatewayDirective) (bool, error) {
	// Silence unused-import risk if atlas vocabulary changes.
	_ = atlas.EffWrite
	if d.Verb == "cancel" {
		return false, g.cancel(ctx, d)
	}
	if d.Verb == "say" {
		return false, g.emit(ctx, d.TaskID, "ack", map[string]any{"task_id": d.TaskID})
	}
	record := gatewayTaskRecord{TaskID: d.TaskID, State: "queued"}
	var unsupported string
	switch {
	case gatewayRoomVerb(d.Verb):
	case d.Verb == "run":
		if _, ok := atlas.LookupTypedTool(d.Args.Tool); d.Args.Tool != "" && !ok {
			unsupported = d.Args.Tool
		}
	case d.Verb == "delegate":
	default:
		if d.Verb == "" {
			return false, errors.New("verb is required")
		}
		unsupported = d.Verb
	}
	if unsupported != "" {
		record.State = "failed"
		record.Reason = "unsupported-tool"
		record.Result = &gatewayResult{Text: gatewayToolUpgrade(unsupported), Exit: 126, Verified: true}
	}
	r, fresh, err := claimGatewayTaskRoute(g.dir, d.IdempotencyKey, d.TaskID, record)
	if err != nil {
		return false, err
	}
	_ = r
	if !fresh {
		if r.Route == "sync" {
			return false, g.adoptSync(ctx, d.IdempotencyKey)
		}
		// Idempotent repeat: publish any still-pending outcome, never re-run.
		_ = g.flushRecord(ctx, d.IdempotencyKey)
		return false, nil
	}
	if record.Result != nil {
		return false, g.flushRecord(ctx, d.IdempotencyKey)
	}
	_ = g.emit(ctx, d.TaskID, "state", map[string]any{"state": "queued", "reason": ""})
	runCtx, cancel := context.WithCancel(ctx)
	g.mu.Lock()
	g.active[d.IdempotencyKey] = gatewayRun{cancel: cancel}
	g.wg.Add(1)
	g.mu.Unlock()
	go g.run(runCtx, d)
	return true, nil
}
