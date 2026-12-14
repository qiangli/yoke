package social_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/social"
)

func TestProfileLinkEvidence(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		if r.URL.Path != "/api/v1/profile/link-proof" || json.NewDecoder(r.Body).Decode(&q) != nil {
			t.Error("unexpected hub request")
			w.WriteHeader(400)
			return
		}
		q["verified"] = q["owner"] == "sample" && q["provider"] == "facebook"
		json.NewEncoder(w).Encode(q)
	}))
	defer hub.Close()
	c := social.Client{BaseURL: hub.URL, Token: "reader"}
	var v social.View
	if err := json.Unmarshal([]byte(`{"id":"sample","card":{"links":["https://www.facebook.com/sample","https://github.com/sample","https://www.linkedin.com/in/sample","https://github.com.example.org/sample"],"link_proofs":[{"url":"https://www.linkedin.com/in/sample","state":"verified"}]}}`), &v); err != nil || len(v.Card.LinkProofs) != 0 {
		t.Fatalf("wire claim: %+v %v", v, err)
	}
	body := "[My card](https://niwota.info/sample)"
	requests := 0
	github := storageTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.String() != "https://raw.githubusercontent.com/sample/sample/HEAD/README.md" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Fatal("unexpected public request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, want := range []string{"backlink", ""} {
		if err := c.VerifyLinks(t.Context(), &v, github); err != nil {
			t.Fatal(err)
		}
		for i, method := range []string{"sign-in", want, "", ""} {
			p := v.Card.LinkProofs[i]
			state := "self-claimed"
			if method != "" {
				state = "verified"
			}
			if p.URL != v.Card.Links[i] || p.State != state || p.Method != method || p.Unavailable {
				t.Fatalf("proof %d: %+v", i, p)
			}
		}
		body = "https://niwota.info/sample-other"
	}
	if requests != 2 {
		t.Fatalf("public reads: %d", requests)
	}
}
