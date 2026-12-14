package social_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qiangli/yoke/pkg/social"
)

func TestProfileFacebookSignIn(t *testing.T) {
	const link = "https://www.facebook.com/example"
	const consent = "https://www.facebook.com/authorize?state=sandbox"
	var pending, linked atomic.Bool
	hub := http.NewServeMux()
	hub.HandleFunc("POST /api/v1/profile/sign-in", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if r.Header.Get("Authorization") != "Bearer owner" || json.NewDecoder(r.Body).Decode(&in) != nil ||
			in["provider"] != "facebook" || len(in) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pending.Store(true)
		json.NewEncoder(w).Encode(social.ProviderConsent{ID: "fixture", Provider: "facebook", Status: "pending", ConsentURL: consent})
	})
	hub.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "sandbox" || r.URL.Query().Get("code") != "fixture-code" || !pending.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		linked.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	hub.HandleFunc("GET /api/v1/profile/sign-in", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer owner" || r.URL.Query().Get("provider") != "facebook" ||
			r.URL.Query().Get("id") != "fixture" || !linked.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(social.ProviderConsent{ID: "fixture", Provider: "facebook", Status: "linked", Link: link})
	})
	hub.HandleFunc("POST /api/v1/profile/link-proof", func(w http.ResponseWriter, r *http.Request) {
		var q map[string]any
		if r.Header.Get("Authorization") != "Bearer reader" || json.NewDecoder(r.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		q["verified"] = linked.Load() && q["owner"] == "sample" && q["provider"] == "facebook" && q["link"] == link
		json.NewEncoder(w).Encode(q)
	})
	hub.HandleFunc("GET /api/v1/profiles/sample", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(social.View{ID: "sample", Card: social.Card{Links: []string{link}}})
	})
	server := httptest.NewServer(hub)
	defer server.Close()
	reader := &social.Client{BaseURL: server.URL, Token: "reader"}
	check := func(owner, url string, want bool) {
		t.Helper()
		got, err := reader.ProviderProof(t.Context(), owner, "facebook", url)
		if err != nil || got != want {
			t.Fatalf("proof for %s %s: %v, %v", owner, url, got, err)
		}
	}
	var start social.ProviderConsent
	raw := mustProfile(t, server.URL, "owner", "sign-in", "facebook", "--json")
	if json.Unmarshal([]byte(raw), &start) != nil || start.ConsentURL != consent || start.ID != "fixture" {
		t.Fatalf("start: %s", raw)
	}
	check("sample", link, false)

	// Route the consent step entirely in memory. No account or external request.
	provider := http.NewServeMux()
	provider.HandleFunc("GET www.facebook.com/authorize", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, server.URL+"/callback?code=fixture-code&state="+r.URL.Query().Get("state"), http.StatusFound)
	})
	browser := httptest.NewRecorder()
	provider.ServeHTTP(browser, httptest.NewRequest(http.MethodGet, start.ConsentURL, nil))
	if browser.Code != http.StatusFound {
		t.Fatal(browser.Code)
	}
	callback := browser.Header().Get("Location")
	for _, want := range []int{http.StatusNoContent, http.StatusBadRequest} {
		resp, err := server.Client().Get(callback)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("callback: %d, want %d", resp.StatusCode, want)
		}
	}
	if _, err := runProfile(t, server.URL, "reader", "sign-in", "facebook", "--request", start.ID); err == nil {
		t.Fatal("another owner retrieved the receipt")
	}
	var result social.ProviderConsent
	raw = mustProfile(t, server.URL, "owner", "sign-in", "facebook", "--request", start.ID, "--json")
	if json.Unmarshal([]byte(raw), &result) != nil || result.Status != "linked" || result.Link != link {
		t.Fatalf("receipt: %s", raw)
	}
	check("sample", link, true)
	raw = mustProfile(t, server.URL, "reader", "show", "sample", "--verify-links", "--json")
	if !strings.Contains(raw, `"state":"verified","method":"sign-in"`) {
		t.Fatal(raw)
	}
	check("other", link, false)
	check("sample", link+"-other", false)
	linked.Store(false)
	check("sample", link, false)
}

func TestProfileProviderRefusesUnboundResponses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "link-proof") {
			w.Write([]byte(`{"owner":"other","provider":"facebook","link":"https://www.facebook.com/example","verified":true}`))
			return
		}
		w.Write([]byte(`{"id":"fixture","provider":"facebook","status":"pending","consent_url":"https://www.facebook.com.example.org/"}`))
	}))
	defer server.Close()
	client := &social.Client{BaseURL: server.URL, Token: "owner"}
	if _, err := client.StartProvider(t.Context(), "facebook"); err == nil {
		t.Fatal("accepted lookalike consent host")
	}
	if ok, err := client.ProviderProof(t.Context(), "sample", "facebook", "https://www.facebook.com/example"); ok || err == nil {
		t.Fatal("accepted another owner's proof")
	}
}
