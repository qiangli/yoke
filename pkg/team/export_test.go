package team

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/steward"
)

// SandboxSteward lets the external test exercise ask without an import cycle
// or opening the account's steward registry.
func SandboxSteward(t *testing.T, name string) string {
	path := fixture(t)
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: name}, steward.LivenessLive, nil
	}
	return path
}
