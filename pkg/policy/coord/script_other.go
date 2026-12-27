//go:build !linux && !darwin

package coord

func processStart(int) (string, bool) { return "", false }

func processScope() (bootID, pidNamespace string) {
	return "", ""
}
