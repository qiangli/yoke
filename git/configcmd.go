package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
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
func splitConfigKey(key string) (section, subsection, name string, err error) {
	first := strings.Index(key, ".")
	last := strings.LastIndex(key, ".")
	if first < 1 || last == len(key)-1 {
		return "", "", "", fmt.Errorf("config: invalid key %q (want section.name)", key)
	}
	section = key[:first]
	name = key[last+1:]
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
		if guardVerb != "" && source != "--global" && (cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf")) {
			return nil, fmt.Errorf("native %s cannot apply %s config includes", guardVerb, source)
		}
		configs = append(configs, cfg)
	}
	return configs, nil
}

// applyBranchOption mutates the typed Branches map (go-git regenerates
// the raw branch section from it on Marshal).
func applyBranchOption(cfg *config.Config, branch, name, value string, unset bool) error {
	b := cfg.Branches[branch]
	if b == nil {
		if unset {
			return nil
		}
		b = &config.Branch{Name: branch}
		if cfg.Branches == nil {
			cfg.Branches = map[string]*config.Branch{}
		}
		cfg.Branches[branch] = b
	}
	if unset {
		value = ""
	}
	switch name {
	case "remote":
		b.Remote = value
	case "merge":
		b.Merge = plumbing.ReferenceName(value)
	case "rebase":
		b.Rebase = value
	case "description":
		b.Description = value
	default:
		return fmt.Errorf("config: branch option %q not supported (remote, merge, rebase, description)", name)
	}
	if b.Remote == "" && b.Merge == "" && b.Rebase == "" && b.Description == "" {
		delete(cfg.Branches, branch)
	}
	return nil
}

// ErrConfigUnset means --unset matched zero or multiple values.
var ErrConfigLock = errors.New("could not lock config file")

var ErrConfigUnset = errors.New("config: expected exactly one value to unset")

// ConfigSet writes (or with unset, removes) a config key. global=false
// targets the repository's .git/config; global=true targets the user's
// global config file (~/.gitconfig or the XDG equivalent), created if
// missing.
func ConfigSet(repoPath, key, value string, global, unset bool) (*Result, error) {
	if err := repositoryEnvironment(repoPath, "config"); err != nil {
		return nil, err
	}
	section, subsection, name, err := splitConfigKey(key)
	if err != nil {
		return nil, err
	}
	if !unset && value == "" {
		return nil, errors.New("config: value required (or pass --unset)")
	}

	apply := func(cfg *config.Config) error {
		if unset && len(rawLookupAll(cfg, section, subsection, name)) != 1 {
			return ErrConfigUnset
		}
		// Sections go-git mirrors into typed maps get regenerated from
		// those maps on Marshal — a raw-only write would be silently
		// dropped. branch.* is useful enough (setting an upstream for
		// pull) to route through the typed map; the others have richer
		// invariants and no compelling config-verb use case.
		switch section {
		case "branch":
			if subsection == "" {
				return fmt.Errorf("config: %q — branch keys are branch.<name>.<option>", key)
			}
			return applyBranchOption(cfg, subsection, name, value, unset)
		case "remote", "submodule", "url":
			return fmt.Errorf("config: %s.* keys are not supported by this git config", section)
		}
		s := cfg.Raw.Section(section)
		if subsection != "" {
			ss := s.Subsection(subsection)
			if unset {
				ss.RemoveOption(name)
			} else {
				ss.SetOption(name, value)
			}
		} else {
			if unset {
				s.RemoveOption(name)
			} else {
				s.SetOption(name, value)
			}
		}
		// Mirror into the typed fields go-git itself consults (commit
		// signatures read cfg.User, and Marshal re-derives the raw user
		// section from the typed struct).
		if section == "user" && subsection == "" {
			switch name {
			case "name":
				if unset {
					cfg.User.Name = ""
				} else {
					cfg.User.Name = value
				}
			case "email":
				if unset {
					cfg.User.Email = ""
				} else {
					cfg.User.Email = value
				}
			}
		}
		return nil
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
	} else if bareGitDir(repoPath) {
		path = filepath.Join(repoPath, "config")
	} else {
		var common string
		_, common, err = mainGitDir(repoPath)
		path = filepath.Join(common, "config")
	}
	if err != nil {
		return nil, err
	}
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	mode := os.FileMode(0666)
	if info, e := os.Stat(path); e == nil {
		mode = info.Mode().Perm()
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConfigLock, err)
	}
	published := false
	defer func() {
		if !published {
			lock.Close()
			os.Remove(lock.Name())
		}
	}()
	cfg := config.NewConfig()
	data, err := os.ReadFile(path)
	if err == nil {
		cfg, err = config.ReadConfig(strings.NewReader(string(data)))
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err := apply(cfg); err != nil {
		return nil, err
	}
	if !global {
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
	}
	out, err := cfg.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := lock.Write(out); err != nil {
		return nil, err
	}
	if err := lock.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(lock.Name(), path); err != nil {
		return nil, err
	}
	published = true
	return &Result{Success: true, Message: fmt.Sprintf("%s %s", verb, key)}, nil
}
