package secrets

import (
	"os"
	"strings"
)

// EnvValueRedactor combines registered app credentials with values of vault
// and credential-named variables. It also masks credential-shaped text.
// It never fetches or renders vault contents. App registrations remain live through
// the shared registry.
func EnvValueRedactor(environ []string) *Redactor {
	redactor := NewRedactor()
	redactor.host = HostRedactor()
	_ = redactor.SetShapeMode(ShapeMask)
	names := VaultEnvNames()
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && isCredentialName(names, name) {
			// Register ignores values too short to mask safely.
			_ = redactor.Register(name, value)
		}
	}
	return redactor
}

// RedactKnownValues masks known environment and host values plus credential-shaped forms
// in one string, using the same policy as log and agent-output writers.
func RedactKnownValues(s string) string {
	return string(EnvValueRedactor(os.Environ()).Redact([]byte(s)))
}
