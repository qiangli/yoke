package throttle

// These are substring heuristics for provider/subscription throttles. Many
// subscription-billed CLIs report rolling-window caps in terminal text instead
// of surfacing a clean HTTP status.
var Signals = []string{
	"usage limit",
	"rate limit",
	"rate_limit",
	"rate-limited",
	"quota",
	"too many requests",
	"429",
	"you've reached your",
	"weekly limit",
	"daily limit",
	"limit reached",
	"try again later",
	"overloaded",
	"insufficient_quota",
	"resource_exhausted",
}
