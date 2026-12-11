package fleet

import "testing"

func TestSatelliteAppBase(t *testing.T) {
	const base = "https://sat.example/matrix/h/peer/app/offer-files-demo"
	for _, suffix := range []string{"", "/", "/files/demo/file%20name"} {
		e, err := ParseSatelliteAppBase(base + suffix)
		if err != nil || e.App != "offer-files-demo" || e.Host != "peer" || e.Satellite != "https://sat.example" {
			t.Fatal(e, err)
		}
	}
	for _, raw := range []string{base + "?key=secret", base + "#frag", base + "/%2e%2e", base + "/a%2fb", base + "/%5c", "http://sat.example/matrix/h/peer/app/offer-x", "https://sat.example/matrix/h/peer/app/files-x", "https://sat.example/matrix/h/peer/app/offer-", "https://user@sat.example/matrix/h/peer/app/offer-demo"} {
		if _, err := ParseSatelliteAppBase(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	if _, err := ParseSatelliteAppURL(base); err == nil {
		t.Error("MCP parser accepted bare offer route")
	}
}

func TestParseOwnerAppBase(t *testing.T) {
	for _, tc := range []struct{ raw, normalized, host, app string }{
		{"https://relay.example.test/matrix/h/owner/app/club/", "https://relay.example.test/matrix/h/owner/app/club", "owner", "club"},
		{"http://127.0.0.1:18080/app/club/", "http://127.0.0.1:18080/app/club", "", "club"},
		{"http://localhost:18080/matrix/h/owner/app/club", "http://localhost:18080/matrix/h/owner/app/club", "owner", "club"},
	} {
		endpoint, err := ParseOwnerAppBase(tc.raw)
		if err != nil || endpoint.URL != tc.normalized || endpoint.Host != tc.host || endpoint.App != tc.app {
			t.Errorf("ParseOwnerAppBase(%q) = %+v, %v", tc.raw, endpoint, err)
		}
	}
	for _, raw := range []string{
		"http://relay.example.test/matrix/h/owner/app/club",
		"https://relay.example.test/app/club",
		"https://user@relay.example.test/matrix/h/owner/app/club",
		"https://relay.example.test/matrix/h/owner/app/club/mcp",
		"https://relay.example.test/matrix/h/owner/app/club?q=1",
		"https://relay.example.test/matrix/h/owner/app/club#",
		"https://relay.example.test/matrix/h/owner/app/%2e%2e",
		"http://127.0.0.1:18080/app%2Fclub/",
		"http://127.0.0.1:18080/app/club%2Fother/",
	} {
		if _, err := ParseOwnerAppBase(raw); err == nil {
			t.Errorf("accepted invalid owner route %q", raw)
		}
	}
}
