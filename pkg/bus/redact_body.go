package bus

import (
	"os"

	"github.com/qiangli/yoke/pkg/secrets"
)

// RedactCrossHostBody masks vault-projected and host-registered secret
// values before text is published to another host or its sender's outbox.
// Credential-shaped text passes through unless it matches a known value.
func RedactCrossHostBody(body string) string {
	r := secrets.EnvValueRedactor(os.Environ())
	// EnvValueRedactor also masks credential SHAPES for log/agent-output
	// records; a post body is member-authored text, so pin this surface to
	// values-only or legitimate credential-shaped words get rewritten.
	_ = r.SetShapeMode(secrets.ShapeReportOnly)
	return string(r.Redact([]byte(body)))
}

// RedactCrossHostSend masks known secret values and reports the attempt through
// LeakReporter before returning. A failing reporter never fails the send.
func RedactCrossHostSend(body, surface, from, to string) string {
	reporter := LeakReporter
	if reporter == nil {
		return RedactCrossHostBody(body)
	}
	masked, names := maskKnownSecrets(body)
	if len(names) > 0 {
		// In line, not in a goroutine: a one-shot command (chat send) exits
		// right after the send, and a report still in flight would be lost.
		// A reporter that panics must not take the send down with it.
		func() {
			defer func() { _ = recover() }()
			reporter(LeakReport{Surface: surface, From: from, To: to, Names: names})
		}()
	}
	return masked
}
