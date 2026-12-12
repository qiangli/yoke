package agentlaunch

import (
	"slices"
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
