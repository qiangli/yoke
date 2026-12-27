// Package artifact provides the Today marks and chat component to browser shells.
package artifact

import _ "embed"

//go:generate go run ../internal/todaymark

//go:embed today_chat.js
var TodayChat string

// Pulse draws the dashboard strip above both Today pages.
//
//go:embed pulse.js
var Pulse string
