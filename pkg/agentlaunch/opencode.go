package agentlaunch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
)

// The system CLI can migrate workspace tables beyond the managed pin.
// Keep each XDG profile separate and reuse its managed root on nested calls.
func managedEnv(tool fleet.Tool) ([]string, error) {
	env := append([]string(nil), tool.CLI.Managed.Env...)
	if tool.Name != "opencode" {
		return env, nil
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		data = filepath.Join(home, ".local", "share")
	}
	if filepath.Base(data) != "bashy-managed" {
		data = filepath.Join(data, "bashy-managed")
	}
	return append(env, "XDG_DATA_HOME="+data), nil
}

// Seed only the sign-in file, before the first database is created. Publish
// a complete private copy without clobbering a concurrent login or linking
// the two CLIs' credentials together.
func seedOpenCodeAuth(env []string) error {
	var data string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "XDG_DATA_HOME="); ok {
			data = v
		}
	}
	if !filepath.IsAbs(data) || filepath.Base(data) != "bashy-managed" {
		return fmt.Errorf("missing managed OpenCode data directory")
	}
	dir := filepath.Join(data, "opencode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dst := filepath.Join(dir, "auth.json")
	for _, p := range []string{dst, filepath.Join(dir, "opencode.db")} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	src, err := os.Open(filepath.Join(filepath.Dir(data), "opencode", "auth.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(dir, ".auth-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, src)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err = os.Link(tmp.Name(), dst); errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}
