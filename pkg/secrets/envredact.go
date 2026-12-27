package secrets

import (
	"os"
	"sort"
	"strings"
)

// ownTokenEnv are bashy's own sign-in variables. They are masked although no
// vault declares them. Other variables with a credential-like name are not:
// SORT_KEY or a key file's path are ordinary text in a mail or a listing.
var ownTokenEnv = []string{"BASHY_FLEET_TOKEN", "BASHY_API_KEY", "CLOUDBOX_TOKEN", "DHNT_API_KEY"}

// EnvValueRedactor combines registered app credentials with vault-projected
// values and bashy's own tokens present in environ and masks credential-shaped key/value forms.
// It never fetches or renders vault contents. Vault names are registered in
// sorted order; app registrations remain live through the shared registry.
func EnvValueRedactor(environ []string) *Redactor {
	redactor := NewRedactor()
	redactor.host = HostRedactor()
	_ = redactor.SetShapeMode(ShapeMask)
	names := make(map[string]struct{}, len(ownTokenEnv))
	for name := range VaultEnvNames() {
		names[name] = struct{}{}
	}
	for _, name := range ownTokenEnv {
		names[name] = struct{}{}
	}
	values := make(map[string]string, len(environ))
	for _, entry := range environ {
		if name, value, ok := strings.Cut(entry, "="); ok {
			values[name] = value
		}
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	for _, name := range sorted {
		value, ok := values[name]
		if !ok {
			continue
		}
		// A value too short to redact safely is skipped: MinRedactedValueLen
		// exists because masking short strings corrupts ordinary output.
		_ = redactor.Register(name, value)
	}
	return redactor
}

// RedactKnownValues masks host and vault values plus credential-shaped forms
// in one string, using the same policy as log and agent-output writers.
func RedactKnownValues(s string) string {
	return string(EnvValueRedactor(os.Environ()).Redact([]byte(s)))
}
