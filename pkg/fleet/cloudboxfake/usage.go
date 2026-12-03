package cloudboxfake

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/usageledger"
)

type usageKey struct {
	account string
	side    string
	row     string
}

type usageEntry struct {
	key        usageKey
	row        usageledger.Row
	seq        int
	supersedes int
}

func (f *Fake) ownsUsageHost(account, host string) bool {
	h := f.hosts[host]
	return h != nil && h.OwnerEmail == account
}

func (f *Fake) reportUsage(w http.ResponseWriter, r *http.Request) *apiError {
	token, e := f.auth(r, usageledger.ScopeWrite)
	if e != nil {
		return e
	}
	var report usageledger.Report
	if e := decode(r, &report); e != nil {
		return e
	}
	if report.Schema != usageledger.ReportSchema {
		return errf(400, "bad_request", "unknown report schema")
	}
	if report.Side != usageledger.SideOfferer && report.Side != usageledger.SideCaller {
		return errf(400, "bad_request", "unknown report side")
	}
	now := f.now()
	if report.Side == usageledger.SideOfferer && !f.ownsUsageHost(token.email, report.ReporterHost) {
		return errf(403, "not_owner", "reporter host is not owned by caller")
	}
	// Validate the entire batch before appending any entries.
	for _, row := range report.Rows {
		if err := row.Validate(report.Side, now); err != nil {
			return errf(400, "bad_request", "%v", err)
		}
		if report.Side == usageledger.SideOfferer && !f.ownsUsageHost(token.email, row.Host) {
			return errf(403, "not_owner", "offer host is not owned by caller")
		}
	}
	if f.usageLatest == nil {
		f.usageLatest = make(map[usageKey]int)
	}
	result := usageledger.ReportResult{Schema: usageledger.ReportResultSchema}
	for _, row := range report.Rows {
		row.Hour = row.Hour.UTC()
		if report.Side == usageledger.SideCaller {
			// Only the authenticated account supplies the caller identity.
			row.Counterparty = ""
		}
		key := usageKey{account: token.email, side: report.Side, row: row.Key()}
		prev := f.usageLatest[key]
		if prev != 0 {
			old := f.usageEntries[prev-1].row
			if row.Calls == old.Calls && row.Units == old.Units {
				result.Unchanged++
				continue
			}
			result.Corrected++
		} else {
			result.Accepted++
		}
		seq := len(f.usageEntries) + 1
		f.usageEntries = append(f.usageEntries, usageEntry{key: key, row: row, seq: seq, supersedes: prev})
		f.usageLatest[key] = seq
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

type usageTotals struct {
	offerer *usageledger.Row
	caller  *usageledger.Row
}

func (f *Fake) usageLedger(w http.ResponseWriter, r *http.Request) *apiError {
	token, e := f.auth(r, usageledger.ScopeRead)
	if e != nil {
		return e
	}
	q := r.URL.Query()
	side := q.Get("side")
	if side != "" && side != usageledger.SideOfferer && side != usageledger.SideCaller {
		return errf(400, "bad_request", "unknown ledger side")
	}
	by := q.Get("by")
	if by == "" {
		by = "tool"
	}
	switch by {
	case "tool", "member", "hour", "host":
	default:
		return errf(400, "bad_request", "unknown ledger grouping")
	}
	until := f.now().UTC()
	if raw := q.Get("until"); raw != "" {
		var err error
		until, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return errf(400, "bad_request", "invalid until: %v", err)
		}
	}
	since := until.AddDate(0, 0, -30)
	if raw := q.Get("since"); raw != "" {
		var err error
		since, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return errf(400, "bad_request", "invalid since: %v", err)
		}
	}
	if since.After(until) {
		return errf(400, "bad_request", "since must be at or before until")
	}
	totals := make(map[string]usageTotals)
	for _, seq := range f.usageLatest {
		entry := f.usageEntries[seq-1]
		row := entry.row
		if row.Hour.Before(since) || !row.Hour.Before(until) ||
			q.Get("host") != "" && q.Get("host") != row.Host ||
			q.Get("tool") != "" && q.Get("tool") != row.Tool {
			continue
		}
		if side == usageledger.SideCaller {
			if entry.key.side != side || entry.key.account != token.email {
				continue
			}
		} else if !f.ownsUsageHost(token.email, row.Host) {
			continue
		}
		if entry.key.side == usageledger.SideCaller {
			row.Counterparty = "member:" + entry.key.account
		} else if entry.key.account != token.email {
			continue
		}
		if q.Get("counterparty") != "" && q.Get("counterparty") != row.Counterparty {
			continue
		}
		key := row.Key()
		total := totals[key]
		if entry.key.side == usageledger.SideCaller {
			total.caller = &row
		} else {
			total.offerer = &row
		}
		totals[key] = total
	}
	ledger := usageledger.Ledger{
		Schema: usageledger.LedgerSchema, By: by,
		Since: since.UTC().Format(time.RFC3339), Until: until.UTC().Format(time.RFC3339),
		Rows: groupUsage(totals, by),
	}
	writeJSON(w, http.StatusOK, ledger)
	return nil
}

// Reconcile at the hourly reporting key before rolling up the query. A
// mismatch in one hour must remain visible even if another hour offsets it.
func groupUsage(totals map[string]usageTotals, by string) []usageledger.LedgerRow {
	type grouped struct {
		usageledger.LedgerRow
		offerer, caller, discrepancy bool
	}
	groups := make(map[string]grouped)
	ordered := make([]string, 0, len(totals))
	for key := range totals {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	for _, key := range ordered {
		total := totals[key]
		src := total.offerer
		if src == nil {
			src = total.caller
		}
		// Every row is per tool (dhnt-usage-v1 grouping); by adds one dimension
		// and every other key, digest included, stays empty.
		row := usageledger.LedgerRow{Tool: src.Tool, OfferClass: src.OfferClass, Unit: src.Unit}
		switch by {
		case "hour":
			row.Hour = src.Hour.Format(time.RFC3339)
		case "host":
			row.Host = src.Host
		case "member":
			row.Counterparty = src.Counterparty
		}
		groupKey := usageGroupKey(row, by)
		group, found := groups[groupKey]
		if !found {
			group.LedgerRow = row
		}
		if offerer := total.offerer; offerer != nil {
			group.offerer = true
			group.Calls += offerer.Calls
			group.Units += offerer.Units
		}
		if caller := total.caller; caller != nil {
			group.caller = true
			group.CallerCalls += caller.Calls
			group.CallerUnits += caller.Units
		}
		if total.offerer == nil || total.caller == nil ||
			total.offerer.Calls != total.caller.Calls || total.offerer.Units != total.caller.Units {
			group.discrepancy = true
		}
		groups[groupKey] = group
	}
	rows := make([]usageledger.LedgerRow, 0, len(groups))
	for _, group := range groups {
		switch {
		case !group.offerer:
			group.Status = usageledger.StatusCallerOnly
		case !group.caller:
			group.Status = usageledger.StatusOffererOnly
		case group.discrepancy:
			group.Status = usageledger.StatusMismatch
		default:
			group.Status = usageledger.StatusMatched
		}
		rows = append(rows, group.LedgerRow)
	}
	sort.Slice(rows, func(i, j int) bool { return usageGroupKey(rows[i], by) < usageGroupKey(rows[j], by) })
	return rows
}

func usageGroupKey(row usageledger.LedgerRow, by string) string {
	fields := []string{row.Tool, row.Counterparty}
	if by == "member" {
		fields[0], fields[1] = fields[1], fields[0]
	}
	return strings.Join(append(fields, row.Host, row.Hour, row.Unit, row.Digest), "\x00")
}
