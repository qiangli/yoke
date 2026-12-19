package node

import (
	"context"
	"strings"
	"testing"
)

func TestMissingRuntimeOffline(t *testing.T) {
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	t.Setenv("BASHY_OFFLINE", "1")
	if _, _, err := Ensure(context.Background(), "24.14.0"); err == nil || !strings.Contains(err.Error(), "BASHY_OFFLINE") {
		t.Fatal(err)
	}
}
