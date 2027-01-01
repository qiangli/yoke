//go:build !darwin && !linux && !windows

package team

import "time"

var firstTick = time.Now()

func awakeTime() (time.Duration, error) { return time.Since(firstTick), nil }
