//go:build !bashy_dks_runtime

package all

import (
	"testing"

	"github.com/qiangli/coreutils/tool"
)

// The default build of the whole userland must leave `nft` to the host; only
// -tags bashy_dks_runtime registers cmds/nft as a general command.
//
// The same assertion with the embedded podman engine linked in as well is
// TestEmbeddedPodmanDoesNotRegisterNFTHostCommand in external/podman/engine.
// It must stay there: see TestCIScopeDoesNotImportEmbeddedPodman.
func TestDefaultBuildDoesNotRegisterNFTHostCommand(t *testing.T) {
	if tool.Lookup("nft") != nil {
		t.Fatal("default build shadows the host nft")
	}
}
