// Package testenv contains process-wide setup for TestMain.
package testenv

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// IsolateHome redirects user state into an existing private temporary directory.
// Call it once before running tests, and remove the directory after the suite.
func IsolateHome(dir string) error {
	forbidden := os.Getenv("BASHY_TEST_FORBIDDEN_HOME")
	if forbidden == "" {
		home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
		if home == "" {
			userHome, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("find the account home before test isolation: %w; set BASHY_HOME before testing", err)
			}
			home = filepath.Join(userHome, ".bashy")
		}
		var err error
		forbidden, err = filepath.Abs(home)
		if err != nil {
			return fmt.Errorf("resolve account's bashy home: %w; set BASHY_HOME to an absolute path before testing", err)
		}
	}
	goEnv, err := exec.Command("go", "env", "-json", "GOMODCACHE", "GOCACHE", "GOPATH", "GOFLAGS").Output()
	if err != nil {
		return fmt.Errorf("read Go settings before isolating test home: %w; make sure go env runs from the package directory", err)
	}
	var env map[string]string
	if err := json.Unmarshal(goEnv, &env); err != nil {
		return fmt.Errorf("decode go env output: %w; make sure go on PATH is the Go toolchain", err)
	}
	env["BASHY_TEST_FORBIDDEN_HOME"] = forbidden
	env["HOME"] = dir
	env["USERPROFILE"] = dir
	env["BASHY_HOME"] = filepath.Join(dir, ".bashy")
	env["XDG_CONFIG_HOME"] = filepath.Join(dir, "config")
	env["XDG_CACHE_HOME"] = filepath.Join(dir, "cache")
	env["XDG_DATA_HOME"] = filepath.Join(dir, "data")
	env["XDG_STATE_HOME"] = filepath.Join(dir, "state")
	env["XDG_RUNTIME_DIR"] = filepath.Join(dir, "run")
	env["APPDATA"] = env["XDG_CONFIG_HOME"]
	env["LOCALAPPDATA"] = env["XDG_CACHE_HOME"]
	if err := os.Mkdir(env["XDG_RUNTIME_DIR"], 0o700); err != nil {
		return fmt.Errorf("create isolated XDG runtime directory: %w; give TestMain a fresh writable temporary directory", err)
	}
	for key, value := range env {
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set %s for test isolation: %w; check the test environment and retry", key, err)
		}
	}
	return nil
}
