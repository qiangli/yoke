//go:build !bashy_dks_runtime

package engine_test

import (
	"testing"

	"github.com/qiangli/coreutils/tool"
	_ "github.com/qiangli/yoke/cmds/all"
	_ "github.com/qiangli/yoke/external/podman/engine"
)

// This test links the whole userland (cmds/all) TOGETHER with the embedded
// podman engine, so it lives here, in the engine's package, and not in
// cmds/all where it was first written. A test file in cmds/all that imports
// this package pulls the podman fork (cgo gpgme, unix-only rlimit) into the
// CI scope that deliberately excludes external/, and that turned the cross-OS
// vet red for windows and linux. cmds/all keeps the half that needs no engine
// (TestDefaultBuildDoesNotRegisterNFTHostCommand) and the guard that stops the
// import coming back (TestCIScopeDoesNotImportEmbeddedPodman).
func TestEmbeddedPodmanDoesNotRegisterNFTHostCommand(t *testing.T) {
	if tool.Lookup("nft") != nil {
		t.Fatal("default build shadows the host nft")
	}
}
