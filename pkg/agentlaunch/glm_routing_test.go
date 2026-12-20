package agentlaunch

import (
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

func TestGLMProjectsStoredZaiKeyToZcode(t *testing.T) {
	l, err := ResolveWithCatalog("glm:glm-5.3", Options{DryRun: true}, func() *fleet.Catalog {
		return fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.ToolName != "zcode" || !slices.Equal(l.CredentialEnvAliases["ZCODE_API_KEY"], secrets.CredentialEnvNames("zai")) {
		t.Fatalf("GLM credential projection = %q via %s", l.CredentialEnvAliases["ZCODE_API_KEY"], l.ToolName)
	}
}

func TestOlderGLMVersionUsesZcodeWithoutCuratedAgent(t *testing.T) {
	l, err := ResolveWithCatalog("glm:glm-5.2", Options{DryRun: true, AllowRetired: true}, func() *fleet.Catalog {
		return fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.ToolName != "zcode" || l.ModelName != "glm-5.2" || l.ManagedTool == nil {
		t.Fatalf("older GLM did not use zcode: %+v", l)
	}
}

func TestZcodeDefaultAndSeats(t *testing.T) {
	c := fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	for name, model := range map[string]string{"zcode": "glm-5.4", "zcode-glm-5.4": "glm-5.4", "zcode-glm-5.3": "glm-5.3", "zcode-glm-5.3-flash": "glm-5.3-flash"} {
		l, err := ResolveWithCatalog(name, Options{DryRun: true, Steer: true, Attended: true}, func() *fleet.Catalog { return c })
		if err != nil || l.Model != model || l.ToolName != "zcode" || len(l.Args) < 3 || !slices.Equal(l.CredentialEnvAliases["ZCODE_API_KEY"], secrets.CredentialEnvNames("zai")) {
			t.Errorf("%s: got %q, %v", name, l.Model, err)
			continue
		}
		for _, want := range []string{"schemaVersion", "defaultModelSelection", "--arg model '" + model + "'", "glm-5.4", "glm-5.3-flash", "glm-5.3", "https://api.z.ai/api/coding/paas/v4"} {
			if !strings.Contains(l.Args[2], want) {
				t.Errorf("%s missing %s", name, want)
			}
		}
	}
}
