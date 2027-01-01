package team

import (
	"time"

	"golang.org/x/sys/unix"
)

// Host uptime excludes sleep and has the same origin across Bashy restarts.
func awakeTime() (time.Duration, error) {
	var ts unix.Timespec
	e := unix.ClockGettime(unix.CLOCK_UPTIME_RAW, &ts)
	return time.Duration(ts.Nano()), e
}
