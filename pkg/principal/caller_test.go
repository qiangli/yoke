package principal

import "testing"

// F4: instance ids are normalised one way: lower-case, an "instance/" prefix
// accepted, anything that is not a UUID ignored.
func TestResolveCallerNormalisesInstances(t *testing.T) {
	const upper = "1B48AC73-A409-4EEA-8251-B250BB6472AD"
	const lower = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	clear := func(t *testing.T) {
		for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL"} {
			t.Setenv(k, "")
		}
	}
	none := func() (string, bool) { return "", false }
	for _, tc := range []struct {
		env             map[string]string
		agent, instance string
	}{
		{map[string]string{"BASHY_PRINCIPAL": "dhnt:agent/" + upper}, "", lower},
		{map[string]string{"BASHY_INSTANCE": "instance/" + upper}, "", lower},
		{map[string]string{"BASHY_INSTANCE": "my-agent", "BASHY_PRINCIPAL": "dhnt:agent/my-agent"}, "my-agent", ""},
		{map[string]string{"BASHY_AGENT": upper}, "", lower},
		{map[string]string{"BASHY_AGENT": "a1", "BASHY_INSTANCE": lower}, "a1", lower},
	} {
		clear(t)
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		c := ResolveCallerWith(none)
		if c.Agent != tc.agent || c.Instance != tc.instance {
			t.Fatalf("%v: resolved %+v, want agent %q instance %q", tc.env, c, tc.agent, tc.instance)
		}
	}
}

// K9 F2C: the instance spellings bus.ExplicitInstanceID accepts, in any case.
func TestResolveCallerAcceptsEveryInstanceSpelling(t *testing.T) {
	const lower = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	for _, spelling := range []string{"instance:" + lower, "@instance/" + lower, "dhnt:agent/" + lower, "INSTANCE/" + lower, "@" + lower} {
		for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL"} {
			t.Setenv(k, "")
		}
		t.Setenv("BASHY_AGENT", spelling)
		if c := ResolveCallerWith(func() (string, bool) { return "", false }); c.Instance != lower || c.Agent != "" {
			t.Fatalf("%q resolved to %+v, want instance %s", spelling, c, lower)
		}
	}
}
