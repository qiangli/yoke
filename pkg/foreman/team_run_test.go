package foreman

import (
	"errors"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestStartRefusedWhilePaused(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	if err := teamrun.Pause("the owner", "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(t.Context(), Options{Root: t.TempDir(), Goal: "x", Agent: "a"}); !errors.Is(err, teamrun.ErrPaused) {
		t.Fatalf("a foreman started during a pause: %v", err)
	}
}
