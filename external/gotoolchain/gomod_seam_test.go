package gotoolchain

import (
	"testing"

	"github.com/qiangli/yoke/pkg/gomod"
)

// Linking the toolchain points `bashy mod` at it: gomod runs the go command
// `bashy go` runs, never a go found on PATH (todo 4fb11a04).
func TestGomodRunsThisToolchain(t *testing.T) {
	if gomod.GoCommand == nil {
		t.Fatal("gotoolchain must set gomod.GoCommand at init")
	}
}
