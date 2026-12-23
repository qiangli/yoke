package providerselector

import (
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

func TestRouteOrderAndOverride(t *testing.T) {
	records := []fleet.Command{
		{Name: "api", Route: "api", Provides: []string{"image.generate"}},
		{Name: "browser", Route: "browser", Provides: []string{"image.generate"}},
		{Name: "oss", Route: "oss", Provides: []string{"image.generate"}},
		{Name: "vendor", Route: "vendor", Provides: []string{"image.generate"}},
	}
	opt := Options{Role: "image.generate", Request: map[string]any{}}
	got, err := Select(Project(records, nil, opt), opt)
	if err != nil || got.Name != "oss" {
		t.Fatalf("auto = %v, %v", got, err)
	}
	for _, tc := range []struct{ route, want string }{{"vendor", "vendor"}, {"browser", "browser"}, {"api", "api"}} {
		opt.Route = tc.route
		got, err = Select(Project(records, nil, opt), opt)
		if err != nil || got.Name != tc.want {
			t.Fatalf("route %s = %v, %v", tc.route, got, err)
		}
	}
	opt.Route = "oss"
	opt.Provider = "api"
	got, err = Select(Project(records, nil, opt), opt)
	if err != nil || got.Name != "api" {
		t.Fatalf("override = %v, %v", got, err)
	}
}
func TestRefusalAndAmbiguity(t *testing.T) {
	records := []fleet.Command{{Name: "paid", Route: "api", Provides: []string{"email.send"}, Effects: []string{"spend"}}, {Name: "sending", Route: "api", Provides: []string{"email.send"}, Effects: []string{"send"}}}
	opt := Options{Role: "email.send"}
	candidates := Project(records, nil, opt)
	for _, c := range candidates {
		if !strings.Contains(c.Rejected, "--yes") {
			t.Fatalf("unguarded: %+v", c)
		}
	}
	if _, err := Select(candidates, opt); err == nil {
		t.Fatal("selected without --yes")
	}
	opt.Yes = true
	if _, err := Select(Project(records, nil, opt), opt); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguity = %v", err)
	}
	opt.Provider = "paid"
	got, err := Select(Project(records, nil, opt), opt)
	if err != nil || got.Name != "paid" {
		t.Fatalf("explicit = %v, %v", got, err)
	}
}
func TestToolCommandProjection(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tools := []fleet.Tool{{Name: "claude", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "plan", Slash: "/plan {args}", Mode: "print"}}}}
	opt := Options{Role: "plan"}
	got, err := Select(Project(nil, tools, opt), opt)
	if err != nil || got.Name != "claude:plan" || got.Route != "vendor" || got.Kind != "tool-command" {
		t.Fatalf("tool = %+v, %v", got, err)
	}
}

func TestToolCommandSpendSendAndAbsentCLI(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, effect := range []string{"spend", "send"} {
		tool := fleet.Tool{Name: "vendor", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "email.send", Slash: "/email.send {args}", Mode: "print", Effects: []string{effect}}}}
		opt := Options{Role: "email.send"}
		candidates := Project(nil, []fleet.Tool{tool}, opt)
		if len(candidates) != 1 || !strings.Contains(candidates[0].Rejected, "--yes") {
			t.Fatalf("effect %s not refused: %+v", effect, candidates)
		}
		opt.Yes = true
		if got, err := Select(Project(nil, []fleet.Tool{tool}, opt), opt); err != nil || got.Name != "vendor:email.send" {
			t.Fatalf("effect %s with --yes = %+v, %v", effect, got, err)
		}
	}
	missing := fleet.Tool{Name: "absent", CLI: fleet.ToolCLI{Binary: "no-such-provider-selector-test-binary"}, Commands: []fleet.ToolCommand{{Name: "plan", Slash: "/plan {args}", Mode: "print"}}}
	opt := Options{Role: "plan", Provider: "absent:plan"}
	candidates := Project(nil, []fleet.Tool{missing}, opt)
	if len(candidates) != 1 || !strings.Contains(candidates[0].Rejected, "not installed") {
		t.Fatalf("absent CLI = %+v", candidates)
	}
	if _, err := Select(candidates, opt); err == nil {
		t.Fatal("selected absent CLI")
	}
}

func TestToolCommandDottedRoleMatchesHeadAndProviderPrefix(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tools := []fleet.Tool{{Name: "agy", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "video", Slash: "/video {args}", Mode: "print"}}}}
	opt := Options{Role: "video.understand"}
	got, err := Select(Project(nil, tools, opt), opt)
	if err != nil || got.Name != "agy:video" || got.Role != "video.understand" || got.Route != "vendor" {
		t.Fatalf("dotted role match = %+v, %v", got, err)
	}
	opt.Provider = "agy"
	got, err = Select(Project(nil, tools, opt), opt)
	if err != nil || got.Name != "agy:video" {
		t.Fatalf("provider prefix = %+v, %v", got, err)
	}
	opt.Provider = "agy:video"
	got, err = Select(Project(nil, tools, opt), opt)
	if err != nil || got.Name != "agy:video" {
		t.Fatalf("full provider = %+v, %v", got, err)
	}
}

// Sprint #626 S5: email.send never selects a read-only command, whether it is
// the seeded claude:email.read or an overlay named for the bare service.
func TestSendRoleNeverSelectsReadOnlyCommand(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claude, ok := fleet.New(fleet.WithRoot(t.TempDir())).Tool("claude")
	if !ok {
		t.Fatal("baseline claude tool missing")
	}
	claude.CLI.Binary = bin
	overlay := fleet.Tool{Name: "vendor", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "email", Slash: "/email {args}", Mode: "print", Effects: []string{"read", "net"}}, {Name: "drive", Slash: "/drive {args}", Mode: "print"}}}
	tools := []fleet.Tool{claude, overlay}
	for _, role := range []string{"email.send", "drive.write"} {
		for _, yes := range []bool{false, true} {
			opt := Options{Role: role, Yes: yes}
			candidates := Project(nil, tools, opt)
			for _, c := range candidates {
				if c.Rejected == "" {
					t.Errorf("%s (yes=%v): read-only %s is selectable", role, yes, c.Name)
				}
			}
			if got, err := Select(candidates, opt); err == nil {
				t.Errorf("%s (yes=%v) selected %+v", role, yes, got)
			}
			for _, p := range []string{"claude", "claude:email.read", "vendor", "vendor:email", "vendor:drive"} {
				opt.Provider = p
				if got, err := Select(Project(nil, tools, opt), opt); err == nil {
					t.Errorf("%s --provider %s selected %+v", role, p, got)
				}
			}
		}
	}
	for role, want := range map[string]string{"email.read": "claude:email.read", "drive.read": "claude:drive.read"} {
		opt := Options{Role: role, Provider: "claude"}
		if got, err := Select(Project(nil, tools, opt), opt); err != nil || got.Name != want {
			t.Errorf("%s = %+v, %v; want %s", role, got, err, want)
		}
	}
	// A bare-service command that declares the send effect may send, with --yes.
	sender := fleet.Tool{Name: "mailer", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "email", Slash: "/email {args}", Mode: "print", Effects: []string{"net", "send"}}}}
	opt := Options{Role: "email.send", Yes: true}
	if got, err := Select(Project(nil, []fleet.Tool{sender}, opt), opt); err != nil || got.Name != "mailer:email" {
		t.Errorf("declared sender = %+v, %v", got, err)
	}
}

func TestInvalidToolCommandIsRejectedAlone(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bad := fleet.Tool{Name: "bad", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "image", Slash: "/image {args}", Mode: "print", Effects: []string{"read", "read"}}}}
	good := fleet.Tool{Name: "good", CLI: fleet.ToolCLI{Binary: bin}, Commands: []fleet.ToolCommand{{Name: "image", Slash: "/image {args}", Mode: "print", Effects: []string{"read"}}}}
	opt := Options{Role: "image", Yes: true}
	candidates := Project(nil, []fleet.Tool{bad, good}, opt)
	for _, c := range candidates {
		if c.Name == "bad:image" && !strings.HasPrefix(c.Rejected, "invalid command record") {
			t.Fatalf("bad:image rejected = %q", c.Rejected)
		}
	}
	got, err := Select(candidates, opt)
	if err != nil || got.Name != "good:image" {
		t.Fatalf("Select = %+v, %v", got, err)
	}
}

func TestCommonWordsVendorFirst(t *testing.T) {
	for _, key := range fleet.MarkerEnvs() {
		t.Setenv(key, "")
	}
	t.Setenv("GROK_SESSION_ID", "session")
	for _, role := range []string{"search", "plan", "review", "delegate"} {
		opt := Options{Role: role}
		choices := []Candidate{{Name: "local", Route: "oss"}, {Name: "copilot:" + role, Route: "vendor"}, {Name: "grok:" + role, Route: "vendor"}}
		check := func(want string) {
			t.Helper()
			if got, err := Select(choices, opt); err != nil || got.Name != want {
				t.Fatalf("%s: got %+v, %v; want %s", role, got, err, want)
			}
		}
		check("grok:" + role)
		opt.Provider = "local"
		check("local")
		opt.Provider = ""
		choices[2].Rejected = "unavailable"
		check("copilot:" + role)
		choices[1].Rejected = "requires confirmation"
		check("local")
	}
}

func TestManagedCommonWordsRespectOverridesAndApproval(t *testing.T) {
	for _, key := range fleet.MarkerEnvs() {
		t.Setenv(key, "")
	}
	t.Setenv("COPILOT_CLI", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cat := fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	var tools []fleet.Tool
	for _, name := range []string{"copilot", "grok"} {
		tool, ok := cat.Tool(name)
		if !ok {
			t.Fatal(name)
		}
		tools = append(tools, tool)
		t.Setenv(fleet.ToolBinaryOverrideEnv(name), exe)
	}
	for _, role := range []string{"search", "plan", "review", "delegate"} {
		opt := Options{Role: role, Yes: role == "delegate"}
		if got, err := Select(Project(nil, tools, opt), opt); err != nil || got.Name != "copilot:"+role {
			t.Errorf("%s = %+v, %v", role, got, err)
		}
	}
	opt := Options{Role: "delegate"}
	if got, err := Select(Project(nil, tools, opt), opt); err == nil {
		t.Errorf("unguarded delegate %+v", got)
	}
	t.Setenv("BASHY_TOOL_BINARY_COPILOT", exe+".missing")
	opt.Role = "search"
	if got, err := Select(Project(nil, tools, opt), opt); err != nil || got.Name != "grok:search" {
		t.Errorf("fallback = %+v, %v", got, err)
	}
}

// A tool: record is a vendor command: the confirmation rule and the record
// checks are the tool-command ones, not the looser registered-command ones.
func TestToolRecordProjection(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	vendor := fleet.Tool{Name: "vendor", Kind: fleet.ToolKindCLI}
	vendor.CLI.Binary = bin
	rec := fleet.Command{Name: "vendor-ask", Tool: "vendor", Route: "vendor", Provides: []string{"ask"}, Effects: []string{"write"}, Exec: []string{"vendor", "{args}"}}
	opt := Options{Role: "ask"}
	for _, tools := range [][]fleet.Tool{nil, {vendor}} {
		got := Project([]fleet.Command{rec}, tools, opt)
		if len(got) != 1 || got[0].Kind != "tool-command" || got[0].Rejected == "" {
			t.Fatalf("tools %d: an unusable record was offered: %+v", len(tools), got)
		}
	}
}
