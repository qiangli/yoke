package secrets

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

type levelVault struct{}

func (levelVault) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"secrets":[{"name":"admin","value":"restricted-fixture"},{"name":"normal","value":"owner-fixture"}]}`)), Header: make(http.Header)}, nil
}
func TestSecretLevels(t *testing.T) {
	configureSecretsTestEnv(t)
	allowRevealForTest(t)
	t.Setenv("WEAVE_AGENT", "")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("BASHY_INSTANCE_UUID", "")
	previous := holdsSteward
	holdsSteward = func(s, _ string) bool { return s == "seat" }
	t.Cleanup(func() { holdsSteward = previous })
	transport := http.DefaultTransport
	http.DefaultTransport = levelVault{}
	t.Cleanup(func() { http.DefaultTransport = transport })
	cfg := Config{Token: "fixture", URL: "https://fixture.invalid"}
	writeDefaultTemplate(t, "KEY=@admin\nNORMAL=@normal\n")
	if _, _, err := executeSecrets(t, cfg, nil, "level", "admin", "steward"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(levelPath())
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("levels file must be private")
	}
	for _, agent := range []string{"worker", "seat", ""} {
		t.Setenv("BASHY_AGENT_ID", agent)
		out, diag, e := executeSecrets(t, cfg, nil, "env")
		if e != nil {
			t.Fatal(e)
		}
		if !strings.Contains(out, "owner-fixture") || strings.Contains(out, "restricted-fixture") != (agent != "worker") {
			t.Fatal("incorrect release for", agent)
		}
		if agent == "worker" && (!strings.Contains(diag, "admin") || !strings.Contains(diag, "bashy ask") || strings.Contains(diag, "restricted-fixture")) {
			t.Fatal("incorrect refusal")
		}
		data, e := os.ReadFile(cacheFile())
		if e != nil || strings.Contains(string(data), "restricted-fixture") || !strings.Contains(string(data), "owner-fixture") {
			t.Fatal("incorrect cache")
		}
	}
	t.Setenv("BASHY_AGENT_ID", "seat")
	inherited := []string{"KEY=inherited", "NORMAL=ordinary"}
	for _, agent := range []string{"worker", "seat"} {
		env := ProjectAgentEnvFor(agent, inherited, inherited, []string{"KEY", "NORMAL"}, map[string][]string{"ALIAS": {"KEY"}})
		if !slices.Contains(env, "NORMAL=ordinary") || slices.Contains(env, "KEY=inherited") != (agent == "seat") || slices.Contains(env, "ALIAS=inherited") != (agent == "seat") {
			t.Fatal("incorrect inherited projection for", agent)
		}
	}
	child := exec.Command("unused")
	child.Env = []string{"BASHY_AGENT_ID=worker"}
	if err := (Client{}).RunProjected(context.Background(), child, "", []string{"admin=KEY"}); err == nil || !strings.Contains(err.Error(), "bashy ask") {
		t.Fatal("exec must refuse before lookup")
	}
	t.Setenv("BASHY_AGENT_ID", "worker")
	if _, _, err := executeSecrets(t, cfg, nil, "level", "admin", "owner"); err == nil {
		t.Fatal("worker changed level")
	}
	if err := writeCache(cacheFile(), []byte("export KEY='restricted-fixture'\n")); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeSecrets(t, Config{}, nil, "env")
	if err != nil || strings.Contains(out, "restricted-fixture") {
		t.Fatal("legacy cache released restricted binding")
	}
}
