package telemetry

import "path/filepath"

// safeCommand permits a bounded command identifier in the new history records.
func safeCommand(raw string) string {
	name := filepath.Base(raw)
	if len(name) == 0 || len(name) > 48 || name == "." || name == ".." {
		return "other"
	}
	for _, c := range name {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' {
			continue
		}
		return "other"
	}
	if looksLikeSecretValue(name) {
		return "other"
	}
	return name
}
