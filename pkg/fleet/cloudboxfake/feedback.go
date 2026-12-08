package cloudboxfake

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
)

type feedbackKey struct {
	account, signature string
	lastSeen           time.Time
}

type feedbackItem struct {
	Signature string              `json:"signature"`
	Source    string              `json:"source"`
	Verb      string              `json:"verb"`
	Class     string              `json:"class"`
	Code      int                 `json:"code"`
	Version   string              `json:"version"`
	OS        string              `json:"os"`
	Arch      string              `json:"arch"`
	Count     int64               `json:"count"`
	Accounts  int                 `json:"accounts"`
	FirstSeen time.Time           `json:"first_seen"`
	LastSeen  time.Time           `json:"last_seen"`
	Sample    feedbackwire.Record `json:"sample"`
}

type feedbackAggregate struct {
	item     feedbackItem
	accounts map[string]struct{}
}

func (f *Fake) postFeedback(w http.ResponseWriter, r *http.Request) *apiError {
	tok, e := f.auth(r)
	if e != nil {
		return e
	}
	if tok.email == "" || tok.satellite != "" {
		return errf(http.StatusForbidden, "insufficient_scope", "feedback requires an account bearer")
	}
	r.Body = http.MaxBytesReader(w, r.Body, feedbackwire.MaxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var batch feedbackwire.Batch
	err := dec.Decode(&batch)
	if err == nil {
		// Consume trailing whitespace to enforce the limit on the whole body.
		if trailing := dec.Decode(new(json.RawMessage)); trailing != io.EOF {
			err = trailing
			if err == nil {
				err = errors.New("multiple JSON values")
			}
		}
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return errf(http.StatusRequestEntityTooLarge, "too_large", "feedback body exceeds 256 KiB")
	case err != nil || batch.Records == nil:
		return errf(http.StatusBadRequest, "bad_request", "expected a feedback records array")
	case len(batch.Records) > feedbackwire.MaxRecords:
		return errf(http.StatusBadRequest, "bad_request", "too many feedback records")
	}
	for _, record := range batch.Records {
		if err := record.Validate(); err != nil {
			return errf(http.StatusBadRequest, "bad_request", "%v", err)
		}
	}
	if f.feedbackSeen == nil {
		f.feedbackSeen = make(map[feedbackKey]struct{})
		f.feedbackItems = make(map[string]*feedbackAggregate)
	}
	result := feedbackwire.Receipt{}
	for _, record := range batch.Records {
		key := feedbackKey{tok.email, record.Signature, record.LastSeen.UTC()}
		if _, seen := f.feedbackSeen[key]; seen {
			continue
		}
		f.feedbackSeen[key] = struct{}{}
		result.Accepted++
		agg := f.feedbackItems[record.Signature]
		if agg == nil {
			agg = &feedbackAggregate{
				item:     feedbackItem{Signature: record.Signature, Source: "client", FirstSeen: record.FirstSeen},
				accounts: make(map[string]struct{}),
			}
			f.feedbackItems[record.Signature] = agg
		}
		item := &agg.item
		item.Count += int64(record.Count)
		agg.accounts[tok.email] = struct{}{}
		item.Accounts = len(agg.accounts)
		if record.FirstSeen.Before(item.FirstSeen) {
			item.FirstSeen = record.FirstSeen
		}
		if item.Sample.Signature == "" || record.LastSeen.After(item.LastSeen) {
			item.LastSeen, item.Sample = record.LastSeen, record
			item.Verb, item.Class, item.Code = record.Verb, record.Class, record.Code
			item.Version, item.OS, item.Arch = record.Version, record.OS, record.Arch
		}
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (f *Fake) getFeedback(w http.ResponseWriter, r *http.Request) *apiError {
	if _, e := f.auth(r, feedbackwire.AdminScope); e != nil {
		return e
	}
	query := r.URL.Query()
	var since time.Time
	var limit int
	var err error
	if query.Has("since") {
		since, err = time.Parse(time.RFC3339, query.Get("since"))
		if err != nil {
			return errf(http.StatusBadRequest, "bad_request", "since must be RFC3339")
		}
	}
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 {
			return errf(http.StatusBadRequest, "bad_request", "limit must be a positive integer")
		}
	}
	items := make([]feedbackItem, 0)
	for _, agg := range f.feedbackItems {
		if !query.Has("since") || !agg.item.LastSeen.Before(since) {
			items = append(items, agg.item)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].LastSeen.Equal(items[j].LastSeen) {
			return items[i].Signature < items[j].Signature
		}
		return items[i].LastSeen.After(items[j].LastSeen)
	})
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	writeJSON(w, http.StatusOK, struct {
		Items []feedbackItem `json:"items"`
	}{items})
	return nil
}
