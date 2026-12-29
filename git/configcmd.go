package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"bytes"
	"github.com/go-git/go-git/v5/config"
	format "github.com/go-git/go-git/v5/plumbing/format/config"
)

type configOverridesKey struct{}

// WithConfigOverrides returns a context carrying git config key=value overrides
// specified via -c arguments.
func WithConfigOverrides(ctx context.Context, overrides map[string]string) context.Context {
	if len(overrides) == 0 {
		return ctx
	}
	existing := ConfigOverridesFromContext(ctx)
	merged := make(map[string]string, len(existing)+len(overrides))
	for k, v := range existing {
		merged[normalizeConfigKey(k)] = v
	}
	for k, v := range overrides {
		merged[normalizeConfigKey(k)] = v
	}
	return context.WithValue(ctx, configOverridesKey{}, merged)
}

// ConfigOverridesFromContext retrieves git config overrides from ctx.
func ConfigOverridesFromContext(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(configOverridesKey{}).(map[string]string); ok {
		return v
	}
	return nil
}

// ConfigGetWithContext reads a config key consulting config overrides in ctx first,
// then repo-local, then global.
func ConfigGetWithContext(ctx context.Context, repoPath, key string) (value string, found bool, err error) {
	if overrides := ConfigOverridesFromContext(ctx); overrides != nil {
		if v, ok := overrides[normalizeConfigKey(key)]; ok {
			return v, true, nil
		}
	}
	return ConfigGet(repoPath, key)
}

// normalizeConfigKey folds section and variable names, preserving the
// case-sensitive subsection (git-config(1), CONFIGURATION FILE).
func normalizeConfigKey(key string) string {
	first, last := strings.IndexByte(key, '.'), strings.LastIndexByte(key, '.')
	if first < 0 {
		return strings.ToLower(key)
	}
	return strings.ToLower(key[:first]) + key[first:last+1] + strings.ToLower(key[last+1:])
}

func canonicalConfigKey(key string) (string, error) {
	section, _, name, err := splitConfigKey(key)
	if err != nil {
		return "", err
	}
	for partIndex, part := range []string{section, name} {
		for i, c := range part {
			alpha := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			if !alpha && !(c >= '0' && c <= '9' && (partIndex == 0 || i > 0)) && c != '-' {
				return "", fmt.Errorf("invalid key: %s", key)
			}
		}
	}
	if name[0] == '-' || strings.ContainsAny(key, "\x00\n") {
		return "", fmt.Errorf("invalid key: %s", key)
	}
	return normalizeConfigKey(key), nil
}

// splitConfigKey parses "section.name" or "section.subsection.name"
// (subsection may itself contain dots, e.g. branch.feat.x.merge —
// everything between the first and last dot is the subsection, same
// rule git uses).
var validConfigSection = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
var validConfigName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

func splitConfigKey(key string) (section, subsection, name string, err error) {
	first := strings.Index(key, ".")
	last := strings.LastIndex(key, ".")
	if first < 1 || last == len(key)-1 {
		return "", "", "", fmt.Errorf("config: invalid key %q (want section.name)", key)
	}
	section = key[:first]
	name = key[last+1:]
	if !validConfigSection.MatchString(section) || !validConfigName.MatchString(name) || strings.ContainsAny(key, "\n\x00") {
		return "", "", "", fmt.Errorf("invalid config key %q", key)
	}
	if first != last {
		subsection = key[first+1 : last]
	}
	return section, subsection, name, nil
}

func rawLookup(cfg *config.Config, section, subsection, name string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	s := cfg.Raw.Section(section)
	if subsection != "" {
		ss := s.Subsection(subsection)
		if ss.HasOption(name) {
			return ss.Option(name), true
		}
		return "", false
	}
	if s.HasOption(name) {
		return s.Option(name), true
	}
	return "", false
}

// globalConfigPath returns the file global writes go to: the first
// existing global-scope config path, else ~/.gitconfig.
func globalConfigPath() (string, error) {
	if p, ok := os.LookupEnv("GIT_CONFIG_GLOBAL"); ok {
		return p, nil
	}
	paths, err := config.ReadPaths(config.GlobalScope)
	if err != nil {
		return "", err
	}
	for i := len(paths) - 1; i >= 0; i-- {
		if _, err := os.Stat(paths[i]); err == nil {
			return paths[i], nil
		}
	}
	return paths[len(paths)-1], nil
}

// ConfigGet reads a config key with git's precedence: repo-local value
// wins over global. found=false (with nil error) means the key is not
// set anywhere — `git config <key>` exits 1 for that case and the CLI
// mirrors it.
func ConfigGet(repoPath, key string) (value string, found bool, err error) {
	values, err := configValues(repoPath, key, "")
	if err != nil || len(values) == 0 {
		return "", false, err
	}
	return values[len(values)-1], true, nil
}

// rawLookupAll returns every value of a multi-valued key in file order.
func rawLookupAll(cfg *config.Config, section, subsection, name string) []string {
	if cfg == nil || !cfg.Raw.HasSection(section) {
		return nil
	}
	s := cfg.Raw.Section(section)
	if subsection != "" {
		if !s.HasSubsection(subsection) {
			return nil
		}
		return s.Subsection(subsection).Options.GetAll(name)
	}
	return s.Options.GetAll(name)
}

// ConfigGetAll reads every value of a multi-valued key, as
// `git config --get-all` does: without a scope it lists system, then
// global, then repo-local values (lowest precedence first); global=true
// reads only the global file. An empty slice with a nil error means the
// key is not set — git exits 1 for that case.
func ConfigGetAll(repoPath, key string, global bool) ([]string, error) {
	scope := ""
	if global {
		scope = "--global"
	}
	return configValues(repoPath, key, scope)
}

func configValues(repoPath, key, scope string) ([]string, error) {
	section, subsection, name, err := splitConfigKey(key)
	if err != nil {
		return nil, err
	}
	cfgs, err := configSources(repoPath, scope)
	if err != nil {
		return nil, err
	}
	var values []string
	for _, cfg := range cfgs {
		values = append(values, rawLookupAll(cfg, section, subsection, name)...)
	}
	return values, nil
}

func configSources(repoPath, scope string) ([]*config.Config, error) {
	return readConfigSources(repoPath, scope, "")
}
func readConfigSources(repoPath, scope, guardVerb string) ([]*config.Config, error) {
	var configs []*config.Config
	var err error
	for _, source := range []string{"--system", "--global", "--local"} {
		if scope != "" && source != scope {
			continue
		}
		var cfg *config.Config
		switch source {
		case "--local":
			if repoPath == "" {
				repoPath = "."
			}
			repo, openErr := openRepo(repoPath)
			if guardVerb == "remote" && errors.Is(openErr, config.ErrRefSpecMalformedSeparator) {
				repo, openErr = openRemoval(repoPath)
				if openErr != nil {
					return nil, openErr
				}
			}
			if openErr != nil {
				if scope == "--local" {
					return nil, openErr
				}
				continue
			}
			cfg, err = repo.Storer.Config()

		case "--system", "--global":
			layer := config.GlobalScope
			if source == "--system" {
				layer = config.SystemScope
			}
			if path, explicit := os.LookupEnv("GIT_CONFIG_SYSTEM"); explicit && scope == "--system" {
				var data []byte // asked for by name, GIT_CONFIG_NOSYSTEM does not hide it
				if data, err = os.ReadFile(path); err == nil {
					cfg = config.NewConfig()
					err = cfg.Unmarshal(data)
				}
			} else if source == "--global" && scope == "" {
				cfg, err = globalConfigForRepo(repoPath)
			} else {
				cfg, err = config.LoadConfig(layer)
			}
		}
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if guardVerb != "" && source == "--system" && (cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf")) {
			return nil, fmt.Errorf("native %s cannot apply %s config includes", guardVerb, source)
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

// ErrConfigUnset means --unset matched zero or multiple values.
var ErrConfigLock = errors.New("could not lock config file")

var ErrConfigUnset = errors.New("config: expected exactly one value to unset")

// ConfigSet writes (or with unset, removes) a config key. global=false
// targets the repository's .git/config; global=true targets the user's
// global config file (~/.gitconfig or the XDG equivalent), created if
// missing.
func ConfigSet(repoPath, key, value string, global, unset bool) (*Result, error) {
	return configSet(context.Background(), repoPath, key, value, global, unset)
}

func configSet(ctx context.Context, repoPath, key, value string, global, unset bool) (*Result, error) {
	if !global {
		if err := checkRepositoryOwner(ctx, repoPath, false); err != nil {
			return nil, err
		}
	}
	if err := repositoryEnvironment(repoPath, "config"); err != nil {
		return nil, err
	}
	section, subsection, name, err := splitConfigKey(key)
	if err != nil {
		return nil, err
	}
	verb := "Set"
	if unset {
		verb = "Unset"
	}

	path := ""
	if global {
		path, err = globalConfigPath()
		if err == nil {
			err = os.MkdirAll(filepath.Dir(path), 0755)
		}
	} else {
		path, err = localConfigPath(repoPath)
	}
	if err != nil {
		return nil, err
	}
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		return editConfig(data, section, subsection, name, value, unset)
	})
	if err != nil {
		return nil, err
	}
	defer pending.drop()
	if err := pending.commit(); err != nil {
		return nil, err
	}
	return &Result{Success: true, Message: fmt.Sprintf("%s %s", verb, key)}, nil
}

func localConfigPath(repoPath string) (string, error) {
	if bareGitDir(repoPath) {
		return filepath.Join(repoPath, "config"), nil
	}
	_, common, err := mainGitDir(repoPath)
	return filepath.Join(common, "config"), err
}

// pendingConfig is an edited settings file that waits, locked, to replace the
// old one, so that a command can refuse before it has changed anything.
type pendingConfig struct {
	path string
	lock *os.File
	free func()
}

// prepareConfig edits the text of a settings file: comments, settings this
// engine does not know and repeated ones stay as they are.
func prepareConfig(path string, edit func([]byte) ([]byte, error)) (_ *pendingConfig, err error) {
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	mode := os.FileMode(0666)
	if info, e := os.Stat(path); e == nil {
		mode = info.Mode().Perm()
	}
	lock, free, err := filesystem.CreateOwnedFile(path+".lock", mode)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfigLock, err)
	}
	p := &pendingConfig{path: path, lock: lock, free: free}
	defer func() {
		if err != nil {
			p.drop()
		}
	}()
	data, err := os.ReadFile(path)
	if err == nil {
		err = os.Chmod(lock.Name(), mode) // as it was, whatever the umask
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	out, err := edit(data)
	if err != nil {
		return nil, err
	}
	if err := format.ReadWithCallback(bytes.NewReader(out), func(string, string, string, string, bool) error { return nil }); err != nil {
		return nil, err
	}
	if _, err := lock.Write(out); err != nil {
		return nil, err
	}
	return p, lock.Close()
}

func (p *pendingConfig) commit() error {
	if p == nil {
		return nil
	}
	return os.Rename(p.lock.Name(), p.path)
}

// drop gives the lock back; after commit it does nothing more.
func (p *pendingConfig) drop() {
	if p != nil {
		_ = p.lock.Close()
		p.free()
	}
}

// configParameters decodes Git's single-quoted command configuration.
// Git quotes keys and values separately, or the whole assignment in older
// versions. Only apostrophe and exclamation mark can interrupt a quoted word.
func configParameters(raw string, visit func(string, string)) error {
	bad := fmt.Errorf("bogus format in GIT_CONFIG_PARAMETERS")
	word := func() (string, bool) {
		var b strings.Builder
		for strings.HasPrefix(raw, "'") {
			part, rest, ok := strings.Cut(raw[1:], "'")
			if !ok {
				return "", false
			}
			b.WriteString(part)
			raw = rest
			if len(raw) < 3 || raw[0] != '\\' || (raw[1] != '\'' && raw[1] != '!') || raw[2] != '\'' {
				return b.String(), true
			}
			b.WriteByte(raw[1])
			raw = raw[2:]
		}
		return "", false
	}

	for raw = strings.TrimSpace(raw); raw != ""; raw = strings.TrimSpace(raw) {
		token, ok := word()
		if !ok {
			return bad
		}
		key, value, legacy := strings.Cut(token, "=")
		if !legacy && strings.HasPrefix(raw, "=") {
			raw = raw[1:]
			if strings.HasPrefix(raw, "'") {
				value, ok = word()
				if !ok {
					return bad
				}
			}
		}
		if raw != "" && !strings.ContainsAny(raw[:1], " \t\n\r") {
			return bad
		}
		key, err := canonicalConfigKey(key)
		if err != nil {
			return bad
		}
		visit(key, value)
	}
	return nil
}

// Append at EOF so an earlier include or an empty reset keeps its order.
func appendSafeDirectory(value string) error {
	path, err := globalConfigPath()
	if err != nil {
		return err
	}
	if st, e := os.Stat(path); e == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("cannot append to non-regular global config file")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	entry, err := editConfig(nil, "safe", "", "directory", value, false)
	if err != nil {
		return err
	}
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		if len(data) > 0 && data[len(data)-1] != '\n' {
			data = append(data, '\n')
		}
		return append(data, entry...), nil
	})
	if err != nil {
		return err
	}
	defer pending.drop()
	return pending.commit()
}
