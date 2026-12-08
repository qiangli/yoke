package cloudboxfake

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
)

func TestFeedbackAPI(t *testing.T) {
	hub := New(t)
	reporter := hub.AddOwner("reporter@example.test")
	other := hub.AddOwner("other@example.test")
	admin := hub.AddToken("maintainer@example.test", feedbackwire.AdminScope)
	now := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)
	newer := feedbackwire.Record{
		Schema: feedbackwire.Schema, Signature: "1234567890abcdef", Verb: "bashy app",
		Cause: "invalid argument", Class: "exit", Code: 2, Version: "test", OS: "darwin",
		Arch: "arm64", Count: 3, FirstSeen: now, LastSeen: now.Add(time.Hour),
	}
	older := newer
	older.Count, older.FirstSeen, older.LastSeen = 2, now.Add(-time.Hour), now
	separate := older
	separate.Signature = "abcdef1234567890"
	call := func(method, path, token string, body []byte, status int, result any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, hub.URL()+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := hub.Master.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d", method, path, resp.StatusCode, status)
		}
		if result != nil {
			if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
				t.Fatal(err)
			}
		}
	}
	post := func(token string, accepted int, records ...feedbackwire.Record) {
		t.Helper()
		body, err := json.Marshal(feedbackwire.Batch{Records: records})
		if err != nil {
			t.Fatal(err)
		}
		var receipt feedbackwire.Receipt
		call(http.MethodPost, feedbackwire.PostPath, token, body, http.StatusOK, &receipt)
		if receipt.Accepted != accepted {
			t.Fatalf("accepted = %d, want %d", receipt.Accepted, accepted)
		}
	}

	post(reporter, 2, newer, separate)
	post(reporter, 0, newer, separate)
	post(reporter, 1, older)
	post(other, 1, older) // The same signature and timestamp on another account.
	call(http.MethodGet, feedbackwire.AdminPath, "", nil, http.StatusUnauthorized, nil)
	call(http.MethodGet, feedbackwire.AdminPath, reporter, nil, http.StatusForbidden, nil)

	var result struct{ Items []feedbackItem }
	call(http.MethodGet, feedbackwire.AdminPath, admin, nil, http.StatusOK, &result)
	if len(result.Items) != 2 || result.Items[1].Signature != separate.Signature {
		t.Fatalf("items = %+v", result.Items)
	}
	item := result.Items[0]
	if item.Signature != newer.Signature || item.Source != "client" || item.Count != 7 || item.Accounts != 2 ||
		!item.FirstSeen.Equal(older.FirstSeen) || !item.LastSeen.Equal(newer.LastSeen) ||
		item.Sample.Count != newer.Count || item.Sample.Cause != newer.Cause ||
		item.Verb != newer.Verb || item.Class != newer.Class || item.Code != newer.Code ||
		item.Version != newer.Version || item.OS != newer.OS || item.Arch != newer.Arch {
		t.Fatalf("aggregate = %+v", item)
	}
	since := url.QueryEscape(now.Add(time.Minute).Format(time.RFC3339))
	for _, query := range []string{"?since=" + since, "?limit=1"} {
		call(http.MethodGet, feedbackwire.AdminPath+query, admin, nil, http.StatusOK, &result)
		if len(result.Items) != 1 || result.Items[0].Signature != newer.Signature {
			t.Fatalf("%s items = %+v", query, result.Items)
		}
	}

	for _, body := range []string{
		`{}`, `{"records":null}`, `{"records":[],"source":"hub"}`, `{"records":[]} {}`,
	} {
		call(http.MethodPost, feedbackwire.PostPath, reporter, []byte(body), http.StatusBadRequest, nil)
	}
	bad := newer
	bad.Schema = "unknown"
	good := newer
	good.Signature = "0000000000000000"
	for _, records := range [][]feedbackwire.Record{{good, bad}, make([]feedbackwire.Record, feedbackwire.MaxRecords+1)} {
		body, err := json.Marshal(feedbackwire.Batch{Records: records})
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPost, feedbackwire.PostPath, reporter, body, http.StatusBadRequest, nil)
	}
	post(reporter, 1, good) // The invalid batch accepted no records.
	body := `{"records":[]}`
	body += strings.Repeat(" ", feedbackwire.MaxBody-len(body))
	call(http.MethodPost, feedbackwire.PostPath, reporter, []byte(body), http.StatusOK, nil)
	call(http.MethodPost, feedbackwire.PostPath, reporter, []byte(body+" "), http.StatusRequestEntityTooLarge, nil)
}
