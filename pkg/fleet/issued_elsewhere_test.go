package fleet

import "testing"

// Umbrella todo 2497342e22c1: a launched agent inherits the attached
// satellite's token as BASHY_FLEET_TOKEN. It is right for the satellite; sent
// to the master it is refused with 401 "token signature is invalid".
func TestInheritedTokenGoesOnlyToItsIssuer(t *testing.T) {
	const master, sat, other = "https://master.example", "https://sat.example", "https://other.example"
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_API_KEY", "")
	writeAgentJSON(t, cfg, map[string]any{
		"cloudbox": map[string]any{"portal_url": master, "host": "h1", "token": "host-token", "owner_email": "o@example.test"},
		"attachments": []map[string]any{
			{"endpoint": sat, "token": "sat-token"},
			{"endpoint": other, "token": "other-token"},
		},
	})
	type resolve func(string, string) (string, string)
	for _, c := range []struct {
		name          string
		resolve       resolve
		env, url, arg string
		base, token   string
	}{
		{"satellite token, master", ResolveMaster, "sat-token", "", "", master, "host-token"},
		{"satellite token, its satellite", ResolveCloud, "sat-token", "", "", sat, "sat-token"},
		{"satellite token, another satellite", ResolveCloud, "sat-token", other, "", other, "other-token"},
		{"host token, master", ResolveMaster, "host-token", "", "", master, "host-token"},
		{"host token, satellite", ResolveCloud, "host-token", "", "", sat, "sat-token"},
		{"account token of the person, master", ResolveMaster, "account-token", "", "", master, "account-token"},
		{"account token of the person, satellite", ResolveCloud, "account-token", "", "", sat, "account-token"},
		{"explicit flag stays the caller's choice", ResolveMaster, "", "", "sat-token", master, "sat-token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("BASHY_FLEET_TOKEN", c.env)
			if base, token := c.resolve(c.url, c.arg); base != c.base || token != c.token {
				t.Fatalf("got base %q token %q, want %q %q", base, token, c.base, c.token)
			}
		})
	}
}
