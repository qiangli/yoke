package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/qiangli/bash/pathconv"
	"gopkg.in/yaml.v3"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/assetring"
	"github.com/qiangli/yoke/pkg/src/home"
)

// A registered app is the web-surface counterpart of a registered command
// (`bashy app add`): a web surface the OPERATOR taught the Apps console, tiled
// beside the panels bashy ships. Proxy apps point at a separately supervised
// loopback server; shaped and site apps are served in-process. The mount is
// always the app's name.
//
// Like commands it has NO embedded ring: bashy ships the mechanism, never a
// catalog of apps (rod, not fish). The console reads the ring as DATA — it
// never execs anything to discover a registered app.

// App is one registered app record: `name:` + `kind: app`.
type App struct {
	RecordLifecycle `yaml:",inline" schema:"-"`
	Name            string   `yaml:"name" json:"name" doc:"app name; also its mount (/<name>/) — one path segment"`
	Kind            string   `yaml:"kind" json:"kind" doc:"always app"`
	Label           string   `yaml:"label,omitempty" json:"label,omitempty" doc:"tile label; default the name"`
	Icon            string   `yaml:"icon,omitempty" json:"icon,omitempty" doc:"SVG path data on a 24 grid, or one emoji"`
	Tip             string   `yaml:"tip,omitempty" json:"tip,omitempty" doc:"tile tooltip"`
	Port            int      `yaml:"port,omitempty" json:"port,omitempty" doc:"proxy only: loopback port the app listens on; the console proxies /<name>/ to it"`
	Start           []string `yaml:"start,omitempty" json:"start,omitempty" doc:"argv shown as the start hint when the app is down (never run by the console)"`
	Auth            string   `yaml:"auth,omitempty" json:"auth,omitempty" doc:"auth tier: system (default), public or custom"`
	LoginPath       string   `yaml:"login_path,omitempty" json:"login_path,omitempty" doc:"custom auth only: app-relative login path"`
	Type            string   `yaml:"type,omitempty" json:"type,omitempty" doc:"app type: proxy (default, a loopback server), shaped (versioned source), or site (live static directory)"`
	Source          string   `yaml:"source,omitempty" json:"source,omitempty" doc:"shaped/site only: absolute source path; a site stays linked to its live directory"`
	Upstream        string   `yaml:"upstream,omitempty" json:"upstream,omitempty" doc:"owner app route for a shaped copy"`

	SignatureVerified bool   `yaml:"signature_verified,omitempty" json:"signature_verified,omitempty" doc:"directory release verified at install"`
	VerifiedRevision  string `yaml:"verified_revision,omitempty" json:"verified_revision,omitempty" doc:"signed source revision at install"`
	ReleaseRevision   string `yaml:"release_revision,omitempty" json:"release_revision,omitempty" doc:"installed CLI build source revision, recorded at source registration"`

	Shaping *AppShaping `yaml:"shaping,omitempty" json:"shaping,omitempty" doc:"trusted shaping kind, build/test argv and service unit"`

	Ring assetring.Ring `yaml:"-" json:"ring"`
}

// AppShaping is operator-owned registry policy, never read from candidate source.
// Build writes {output}: a CLI binary or a service image-ID receipt file.
// Test may use {artifact}; both commands may use {revision}.
// ProfilePageBinding fixes the owner identity and the one card a shaped app
// can read or publish. It belongs to the operator's registry.
type ProfilePageBinding struct {
	ProfileID    string `yaml:"profile_id" json:"profile_id" doc:"paired owner's profile ID"`
	Circle       string `yaml:"circle" json:"circle" doc:"existing card key"`
	Owner        string `yaml:"owner" json:"owner" doc:"canonical authenticated owner shaping principal"`
	OwnerSession string `yaml:"owner_session,omitempty" json:"owner_session,omitempty" doc:"owner's paired console session principal"`
}

// OwnsPrincipal ties the operator's explicitly configured console identity
// to the same shaping owner and version line as the canonical principal.
func (b ProfilePageBinding) OwnsPrincipal(principal string) bool {
	return principal != "" && (strings.EqualFold(principal, b.Owner) ||
		(b.OwnerSession != "" && strings.EqualFold(principal, b.OwnerSession)))
}

type AppShaping struct {
	ProfilePage *ProfilePageBinding `yaml:"profile_page,omitempty" json:"profile_page,omitempty" doc:"fixed niwota profile page binding (web)"`
	Kind        string              `yaml:"kind,omitempty" json:"kind,omitempty" doc:"web (default), cli or service"`
	Build       []string            `yaml:"build,omitempty" json:"build,omitempty" doc:"trusted build argv; {output} is required for cli/service"`
	Test        []string            `yaml:"test,omitempty" json:"test,omitempty" doc:"trusted test argv; optional {artifact} and {revision}"`
	Service     string              `yaml:"service,omitempty" json:"service,omitempty" doc:"service kind only: existing container-backed service unit"`
}

func (s AppShaping) Validate() error {
	if binding := s.ProfilePage; binding != nil {
		if (s.Kind != "" && s.Kind != "web") || strings.TrimSpace(binding.ProfileID) == "" ||
			strings.TrimSpace(binding.Circle) == "" || len(binding.Circle) > 64 ||
			strings.TrimSpace(binding.Owner) == "" ||
			(binding.OwnerSession != "" && !strings.HasPrefix(binding.OwnerSession, "os:") && !strings.HasPrefix(binding.OwnerSession, "device:")) {
			return fmt.Errorf("fleet: profile page requires a web app, profile ID, circle and owner")
		}
	}
	switch s.Kind {
	case "", "web":
		if len(s.Build) > 0 || len(s.Test) > 0 || s.Service != "" {
			return fmt.Errorf("fleet: web shaping uses its existing frozen source contract")
		}
		return nil
	case "cli", "service":
	default:
		return fmt.Errorf("fleet: shaping kind %q: want web, cli or service", s.Kind)
	}
	if len(s.Build) == 0 || len(s.Test) == 0 || strings.TrimSpace(s.Build[0]) == "" || strings.TrimSpace(s.Test[0]) == "" {
		return fmt.Errorf("fleet: %s shaping needs build and test argv", s.Kind)
	}
	output := false
	for _, arg := range s.Build {
		if strings.Contains(arg, "{output}") {
			output = true
		}
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("fleet: shaping build argv contains NUL")
		}
	}
	for _, arg := range s.Test {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("fleet: shaping test argv contains NUL")
		}
	}
	if !output {
		return fmt.Errorf("fleet: shaping build argv must name {output}")
	}
	if s.Kind == "service" {
		if s.Service == "" {
			return fmt.Errorf("fleet: service shaping needs a unit")
		}
		if err := validName(s.Service); err != nil {
			return err
		}
	} else if s.Service != "" {
		return fmt.Errorf("fleet: cli shaping does not name a service unit")
	}
	return nil
}
func (a App) ShapingKind() string {
	if a.Shaping == nil || a.Shaping.Kind == "" {
		return "web"
	}
	return a.Shaping.Kind
}

// AppValidator is the embedding console's check of an app record — reserved
// mounts, icon safety, the ports and tiers it accepts. INJECTED because the
// console reads this package, so it cannot be imported from here.
type AppValidator func(App) error

// WithAppValidate supplies the console's record check to `app add`/`set`.
func WithAppValidate(f AppValidator) Option { return func(c *Config) { c.appValidate = f } }

// ParseApp reads an app asset. name is the fallback identity.
func ParseApp(name string, body []byte, src assetring.Source) (App, error) {
	var a App
	dec := yaml.NewDecoder(strings.NewReader(string(body)))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil && !strings.Contains(err.Error(), "EOF") {
		return App{}, fmt.Errorf("fleet: app %q: %w", name, err)
	}
	if a.Name == "" {
		a.Name = name
	}
	if a.Kind == "" {
		a.Kind = KindApp
	}
	if src != nil {
		a.Ring = src.Ring()
	}
	if a.IsShaped() && samePath(a.Source, filepath.Join(home.Home(), "src", a.Name)) {
		a.Source = home.RelocatedCheckout(a.Source)
	}
	return a, nil
}

// Validate is the structural check this package can make on its own.
func (a App) Validate() error {
	if err := validName(a.Name); err != nil {
		return err
	}
	if strings.ContainsAny(a.Name, " \t\r\n") {
		return fmt.Errorf("fleet: app name %q: no whitespace", a.Name)
	}
	if a.Kind != "" && a.Kind != KindApp {
		return fmt.Errorf("fleet: app %q: kind %q, want %s", a.Name, a.Kind, KindApp)
	}
	if a.Shaping != nil {
		if err := a.Shaping.Validate(); err != nil {
			return err
		}
		if a.Type != AppTypeShaped {
			return fmt.Errorf("fleet: shaping policy requires type shaped")
		}
	}
	if a.Upstream != "" {
		fix := fmt.Sprintf("inspect the registry entry with `bashy app show %s`", shellArg(a.Name))
		if !a.IsShaped() || a.ShapingKind() != "web" || (a.Shaping != nil && a.Shaping.ProfilePage != nil) {
			return fmt.Errorf("fleet: upstream requires a shaped web copy without a profile-page binding. Fix: %s", fix)
		}
		_, directory := directoryRoute(a.Upstream)
		if _, err := ParseOwnerAppBase(a.Upstream); err != nil && !(directory && a.SignatureVerified && a.VerifiedRevision != "") {
			return fmt.Errorf("fleet: invalid upstream route: %w. Fix: %s", err, fix)
		}
	}
	switch a.Type {
	case "", AppTypeProxy:
		if a.Source != "" {
			return fmt.Errorf("fleet: app %q: source is valid only with type %s or %s", a.Name, AppTypeShaped, AppTypeSite)
		}
	case AppTypeShaped:
		// A shaped app is served by the console from its source tree. A
		// server it declares (shaped.json, pkg/shape/appserver) is built and
		// started per revision on a port the console picks, so a fixed port
		// would be a lie either way.
		if a.Port != 0 {
			return fmt.Errorf("fleet: app %q: a %s app has no port", a.Name, AppTypeShaped)
		}
		if !filepath.IsAbs(a.Source) {
			return fmt.Errorf("fleet: app %q: a %s app needs an absolute --source checkout", a.Name, AppTypeShaped)
		}
		return nil
	case AppTypeSite:
		if a.Port != 0 {
			return fmt.Errorf("fleet: app %q: a %s app has no port", a.Name, AppTypeSite)
		}
		if len(a.Start) != 0 {
			return fmt.Errorf("fleet: app %q: a %s app has no start argv", a.Name, AppTypeSite)
		}
		if !filepath.IsAbs(a.Source) {
			return fmt.Errorf("fleet: app %q: a %s app needs an absolute --source directory", a.Name, AppTypeSite)
		}
		st, err := os.Stat(a.Source)
		if err != nil {
			return fmt.Errorf("fleet: app %q: site source: %w", a.Name, err)
		}
		if !st.IsDir() {
			return fmt.Errorf("fleet: app %q: site source %q is not a directory", a.Name, a.Source)
		}
		return nil
	default:
		return fmt.Errorf("fleet: app %q: type %q, want %s, %s or %s", a.Name, a.Type, AppTypeProxy, AppTypeShaped, AppTypeSite)
	}
	if a.Port < 1 || a.Port > 65535 {
		return fmt.Errorf("fleet: app %q: port %d out of range (--port N)", a.Name, a.Port)
	}
	return nil
}

// App types. Proxy is the default: a separately supervised loopback server.
// Shaped apps are versioned source trees the console serves per principal.
const (
	AppTypeProxy  = "proxy"
	AppTypeShaped = "shaped"
	AppTypeSite   = "site"
)

// IsShaped reports whether the console serves this app from its source tree.
func (a App) IsShaped() bool { return a.Type == AppTypeShaped }

// IsSite reports whether the console serves this app from a linked live directory.
func (a App) IsSite() bool { return a.Type == AppTypeSite }

// Apps returns every registered app, name-sorted, across the shared and
// local rings. Entries that fail to parse are reported, never hidden.
func (c *Catalog) Apps() ([]App, []error) {
	var errs []error
	cat := &assetring.Catalog[App]{
		Sources: c.Sources(dirApps),
		Parse: func(n string, b []byte, s assetring.Source) App {
			errs = append(errs, sourceWarnings(s)...)
			a, err := ParseApp(n, b, s)
			if err != nil {
				errs = append(errs, parseErr{Name: n, Err: err})
				return App{Name: n, Kind: KindApp, Ring: s.Ring()}
			}
			return a
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	out := make([]App, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Entry)
	}
	return out, errs
}

// App resolves a registered app by name.
func (c *Catalog) App(name string) (App, bool) {
	apps, _ := c.Apps()
	for _, a := range apps {
		if a.Name == name {
			return a, true
		}
	}
	return App{}, false
}

// checkApp is every rule an app write answers to: the structural check and
// the embedding console's own (reserved mounts, icon safety, ports, tiers).
func (c *Catalog) checkApp(a App) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if c.cfg.appValidate != nil {
		if err := c.cfg.appValidate(a); err != nil {
			return fmt.Errorf("fleet: app %q: %w", a.Name, err)
		}
	}
	return nil
}

// appSourcePath spells an app's source directory natively for goos. On
// Windows bashy's own $PWD is an MSYS drive path (/c/Users/...), which
// Windows does not treat as absolute; a source recorded that way would be
// refused (and could not be served), so it is stored in drive form.
func appSourcePath(goos, source string) string {
	if goos == "windows" && source != "" {
		return pathconv.NativePath(source)
	}
	return source
}

// SaveApp validates and writes an app into the local store.
func (c *Catalog) SaveApp(a App) error {
	return c.saveApp(a, trustedDirectoryKey)
}

func (c *Catalog) saveApp(a App, lookup directoryKeyLookup) error {
	a.Kind = KindApp
	a.Source = appSourcePath(runtime.GOOS, a.Source)
	if a.IsShaped() {
		previous, registered := c.App(a.Name)
		a.SignatureVerified, a.VerifiedRevision = false, ""
		if registered && previous.Source == a.Source && previous.SignatureVerified {
			a.SignatureVerified, a.VerifiedRevision = true, previous.VerifiedRevision
		}
		if registered && previous.Upstream != "" {
			a.Upstream = previous.Upstream
		}
		// Validate policy before acquisition so a reserved mount or malformed
		// record cannot leave an orphaned managed checkout behind.
		prospective := a
		prospective.Source = shapedManagedDir(a.Name)
		if abs, err := filepath.Abs(prospective.Source); err == nil {
			prospective.Source = abs
		}
		if err := c.checkApp(prospective); err != nil {
			return err
		}
		if err := importShapedApp(&a, lookup); err != nil {
			return err
		}
		if a.ShapingKind() == "cli" && a.ReleaseRevision == "" {
			if registered && previous.IsShaped() && previous.ShapingKind() == "cli" {
				// Editing a legacy record must not certify a new source identity.
				a.ReleaseRevision = previous.ReleaseRevision
			} else {
				revision, err := ygit.ResolveCommit(a.Source, "HEAD")
				if err != nil {
					return fmt.Errorf("fleet: record installed CLI source: %w", err)
				}
				a.ReleaseRevision = revision
			}
		}
	} else if err := c.checkApp(a); err != nil {
		return err
	}
	data, err := Marshal(a)
	if err != nil {
		return err
	}
	return writeEntry(c.NounDir(dirApps), a.Name, data)
}

// MaterializeApp copies an app into the local store if needed and returns
// the path an editor should open.
func (c *Catalog) MaterializeApp(name string) (string, error) {
	a, ok := c.App(name)
	if !ok {
		return "", fmt.Errorf("fleet: no registered app %q", name)
	}
	if a.Ring != ringLocal() {
		if err := c.SaveApp(a); err != nil {
			return "", err
		}
	}
	return entryPath(c.NounDir(dirApps), a.Name)
}

// RemoveApp deletes an app from the local store.
func (c *Catalog) RemoveApp(name string) error {
	return removeEntry(c.NounDir(dirApps), dirApps, name)
}
