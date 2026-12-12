package fleet

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/core/assetring"
	"github.com/qiangli/yoke/pkg/core/ref"
	"github.com/spf13/cobra"
)

// Config assembles the rings a Catalog reads. Build one with New.
type Config struct {
	root    string
	rootSet bool                          // root came from WithRoot, not the environment
	shared  map[string][]assetring.Source // noun → extra read-only Sources
	noLocal bool

	reservedName ReservedName
	commandProbe CommandProbe
	hooks        Hooks
}

// ReservedName reports whether a command name is already taken by something
// the embedding shell ships — a builtin, an applet, a front-door verb, a
// managed external, an alias, a skill — and by what. INJECTED for the usual
// reason: only the binary knows its whole command surface, and this package
// must not import it. Without it `commands add` checks only the ring itself.
type ReservedName func(name string) (holder string, taken bool)

// CommandProbe is an extra per-record check the binary can wire into
// `commands verify` — a script body's syntax, say — beyond what this package
// can see. Reports !ok with a reason; a nil probe skips nothing silently
// (verify says the probe is unwired).
type CommandProbe func(rec Command) (reason string, ok bool)

// Option configures a Catalog.
type Option func(*Config)

// WithReservedNames supplies the embedding shell's command surface so
// `commands add`/`set` refuse a name that already resolves to something bashy
// ships, and `commands list`/`verify` report a ring entry a newer bashy has
// since shadowed.
func WithReservedNames(f ReservedName) Option { return func(c *Config) { c.reservedName = f } }

// WithCommandProbe supplies an extra verification step for registered
// commands (see CommandProbe).
func WithCommandProbe(p CommandProbe) Option { return func(c *Config) { c.commandProbe = p } }

// WithRoot pins the local store's parent directory.
//
// An explicit root also disables the per-noun $BASHY_*_DIR overrides: a
// caller that named a root meant that root, and ambient environment must
// not redirect writes out of it.
func WithRoot(dir string) Option {
	return func(c *Config) { c.root, c.rootSet = dir, true }
}

// WithSource adds a read-only source for one noun, above the baseline and
// below the local store.
func WithSource(noun string, src assetring.Source) Option {
	return func(c *Config) {
		if c.shared == nil {
			c.shared = map[string][]assetring.Source{}
		}
		c.shared[noun] = append(c.shared[noun], src)
	}
}

// WithoutLocalStore drops the host-local ring. Tests use it to read the
// baseline without touching the developer's real store.
func WithoutLocalStore() Option { return func(c *Config) { c.noLocal = true } }

// Catalog reads the merged fleet across every ring.
type Catalog struct {
	cfg Config
}

// Root reports the local store's parent directory.
func (c *Catalog) Root() string { return c.cfg.root }

// NounDir resolves a noun's local store, honoring the per-noun environment
// overrides only when the root itself came from the environment.
func (c *Catalog) NounDir(noun string) string {
	if c.cfg.rootSet {
		return filepath.Join(c.cfg.root, noun)
	}
	if f := c.cfg.hooks.NounDir; f != nil {
		return f(c.cfg.root, noun)
	}
	return coreNounDir(c.cfg.root, noun)
}

type builtinOnlySource struct {
	assetring.Source
	names []string
	set   map[string]bool
}

func BuiltinToolSource(src assetring.Source) assetring.Source {
	names, err := src.Names()
	if err != nil {
		return src
	}
	var builtinNames []string
	builtinSet := make(map[string]bool, len(names))
	for _, n := range names {
		body, ok := src.Body(n)
		if !ok {
			continue
		}
		t, err := ParseTool(n, body, src)
		if err == nil && t.Builtin {
			builtinNames = append(builtinNames, n)
			builtinSet[n] = true
		}
	}
	return &builtinOnlySource{
		Source: src,
		names:  builtinNames,
		set:    builtinSet,
	}
}

func (s *builtinOnlySource) Names() ([]string, error) {
	return append([]string(nil), s.names...), nil
}

// Fingerprint forwards to the wrapped source: the builtin subset is a pure
// function of its entries.
func (s *builtinOnlySource) Fingerprint() (string, bool) {
	if f, ok := s.Source.(assetring.Fingerprinter); ok {
		return f.Fingerprint()
	}
	return "", false
}

func (s *builtinOnlySource) Body(name string) ([]byte, bool) {
	if !s.set[name] {
		return nil, false
	}
	return s.Source.Body(name)
}

func (s *builtinOnlySource) File(name, rel string) ([]byte, bool) {
	if !s.set[name] {
		return nil, false
	}
	return s.Source.File(name, rel)
}

func (s *builtinOnlySource) Files(name string) ([]string, error) {
	if !s.set[name] {
		return nil, nil
	}
	return s.Source.Files(name)
}

// parseErr records an entry that could not be read. A catalog reports
// broken entries; it never hides them behind a shorter list.
type ParseErr struct {
	Name string
	Err  error
}

func (e ParseErr) Error() string { return e.Name + ": " + e.Err.Error() }

// Tools returns every agentic-CLI tool, name-sorted.
//
// The asset registry's tool namespace is shared with MCP-style function
// kits (kind func/web/system). Those are not fleet tools and are omitted;
// pass all=true to see them.
func (c *Catalog) Tools(all bool) ([]Tool, []error) {
	key := "tools:cli"
	if all {
		key = "tools:all"
	}
	load := func() ([]Tool, []error) { return c.loadTools(all) }
	if memo := c.cfg.hooks.MemoTools; memo != nil {
		return memo(key, load)
	}
	return load()
}

// loadTools reads the tool rings. Tools memoizes it per ring fingerprint.
func (c *Catalog) loadTools(all bool) ([]Tool, []error) {
	var errs []error
	cat := &assetring.Catalog[Tool]{
		Sources: c.Sources(dirTools),
		Parse: func(n string, b []byte, s assetring.Source) Tool {
			errs = append(errs, SourceWarnings(s)...)
			t, err := ParseTool(n, b, s)
			if err != nil {
				errs = append(errs, ParseErr{n, err})
				return Tool{Name: n, Ring: s.Ring()}
			}
			return t
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	out := make([]Tool, 0, len(rows))
	for _, r := range rows {
		if !all && !r.Entry.IsCLI() {
			continue
		}
		if validate := c.cfg.hooks.ValidateTool; validate != nil {
			errs = validate(r.Entry, errs)
		} else {
			if err := r.Entry.ValidateAuth(); err != nil {
				errs = append(errs, err)
			}
		}
		out = append(out, r.Entry)
	}
	return out, errs
}

// Tool resolves a tool by canonical name or alias.
func (c *Catalog) Tool(name string) (Tool, bool) {
	tools, _ := c.Tools(true)
	for _, t := range tools {
		for _, n := range t.Names() {
			if n == name {
				return t, true
			}
		}
	}
	return Tool{}, false
}

// Models returns every model, name-sorted.
func (c *Catalog) Models() ([]Model, []error) {
	if memo := c.cfg.hooks.MemoModels; memo != nil {
		return memo(c.loadModels)
	}
	return c.loadModels()
}

// loadModels reads the model rings. Models memoizes it per ring fingerprint.
func (c *Catalog) loadModels() ([]Model, []error) {
	var errs []error
	cat := &assetring.Catalog[Model]{
		Sources: c.Sources(dirModels),
		Parse: func(n string, b []byte, s assetring.Source) Model {
			errs = append(errs, SourceWarnings(s)...)
			m, err := c.parseModel(n, b, s)
			if err != nil {
				errs = append(errs, ParseErr{n, err})
				return Model{Name: n, Ring: s.Ring()}
			}
			return m
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	out := make([]Model, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Entry)
	}
	if f := c.cfg.hooks.DecorateModels; f != nil {
		f(out)
	}
	return out, errs
}

// Model resolves a model by canonical name or alias — including the derived
// family alias, so `opus` finds whichever opus is newest.
func (c *Catalog) Model(name string) (Model, bool) {
	models, _ := c.Models()
	for _, m := range models {
		for _, n := range m.Names() {
			if n == name {
				return m, true
			}
		}
	}
	return Model{}, false
}

// AgentEntries returns every agent declared by the merged file ring, including
// entries whose canonical names collide. Resolution needs the complete set so
// it can fail closed; Agents applies the user-facing one-row-per-NAME policy on
// top of it.
func (c *Catalog) AgentEntries() ([]Agent, []error) {
	// Decorations and the retired-dependency check read models and tools,
	// so the memo key covers all three rings.
	if memo := c.cfg.hooks.MemoAgents; memo != nil {
		return memo(c.loadAgentEntries)
	}
	return c.loadAgentEntries()
}

// loadAgentEntries reads the agent rings. AgentEntries memoizes it.
func (c *Catalog) loadAgentEntries() ([]Agent, []error) {
	var errs []error
	cat := &assetring.Catalog[AgentFile]{
		Sources: c.Sources(dirAgents),
		Parse: func(n string, b []byte, s assetring.Source) AgentFile {
			errs = append(errs, SourceWarnings(s)...)
			f, err := ParseAgentFile(n, b, s)
			if err != nil {
				errs = append(errs, ParseErr{n, err})
				return AgentFile{}
			}
			return f
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	var out []Agent
	for _, r := range rows {
		out = append(out, r.Entry.Agents...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	// Model parse errors are not agent parse errors — they surface in
	// `models list`, and here they already show up as a dangling binding.
	models, _ := c.Models()
	if f := c.cfg.hooks.DecorateAgents; f != nil {
		f(out, models)
	}
	tools, _ := c.Tools(true)
	dependencies := map[string]RecordLifecycle{}
	for _, t := range tools {
		for _, n := range t.Names() {
			dependencies[KindTool+":"+n] = t.RecordLifecycle
		}
	}
	for _, m := range models {
		for _, n := range m.Names() {
			dependencies[KindModel+":"+n] = m.RecordLifecycle
		}
	}
	for i := range out {
		for _, dep := range []struct{ kind, name string }{{KindTool, out[i].Tool}, {KindModel, out[i].Model}} {
			if err := dependencies[dep.kind+":"+dep.name].CheckRetired(dep.kind, dep.name); err != nil {
				out[i].Unavailable = "unavailable: dependency retired: " + err.Error()
				break
			}
		}
	}
	return out, errs
}

// Agents returns every agent across every file, nickname-sorted.
func (c *Catalog) Agents() ([]Agent, []error) {
	entries, errs := c.AgentEntries()
	var out []Agent
	seen := map[string]Agent{}
	for _, a := range entries {
		key := strings.ToLower(strings.TrimSpace(a.Name))
		if previous, ok := seen[key]; ok {
			errs = append(errs, fmt.Errorf(
				"fleet: duplicate agent NAME %q (%s and %s); every agent identity must have one unique NAME",
				a.Name, previous.MatrixKey(), a.MatrixKey()))
			continue
		}
		seen[key] = a
		out = append(out, a)
	}
	return out, errs
}

// Agent resolves an agent by nickname, human name, family alias, or declared
// alias. It also accepts a bare tool:model binding, so `claude:opus4.8` names
// its agent even before anyone has nicknamed it.
func (c *Catalog) Agent(name string) (Agent, bool) {
	agents, _ := c.AgentEntries()
	canonicalCount := map[string]int{}
	for _, a := range agents {
		canonicalCount[strings.ToLower(strings.TrimSpace(a.Name))]++
	}
	unique := func(matches []Agent) (Agent, bool) {
		if len(matches) != 1 || canonicalCount[strings.ToLower(strings.TrimSpace(matches[0].Name))] != 1 {
			return Agent{}, false
		}
		return matches[0], true
	}
	matchNames := func(equal func(string) bool) []Agent {
		var matches []Agent
		for _, a := range agents {
			for _, n := range a.Names() {
				if equal(n) {
					matches = append(matches, a)
					break
				}
			}
		}
		return matches
	}

	exact := matchNames(func(n string) bool { return n == name })
	if len(exact) > 0 {
		return unique(exact)
	}
	// GLM is Z.ai's CLI lane. Keep an explicitly named opencode agent or
	// opencode:model binding available, but route the generic GLM spelling
	// through zcode before the normal tool:model lookup.
	if tool, model, ok := strings.Cut(name, ":"); ok && strings.EqualFold(tool, "glm") && model != "" {
		name = "zcode:" + model
	}
	if tool, model, ok := strings.Cut(name, ":"); ok {
		// The model half is resolved through the catalog, not string-matched,
		// so `claude:opus` finds the agent bound to the newest Opus the same way the
		// bare name `opus` finds the model. A binding you can type is worth
		// little if it only accepts the exact version string.
		if m, found := c.Model(model); found {
			model = m.Name
		}
		var matches []Agent
		for _, a := range agents {
			if a.Tool == tool && a.Model == model {
				matches = append(matches, a)
			}
		}
		if len(matches) == 1 {
			return unique(matches)
		}
		// Several identities share the binding (seat clones, managers). The
		// binding still names ONE agent: the canonical <tool>-<model> one,
		// whose name is the binding itself; the others stay reachable by
		// their own names. No canonical agent -> ambiguous, never a guess.
		for _, a := range matches {
			if strings.EqualFold(a.Name, tool+"-"+model) {
				return unique([]Agent{a})
			}
		}
		if len(matches) > 0 {
			return Agent{}, false
		}
	}
	// Case-insensitive fallback, exact match having failed: a nickname is a
	// human name (`Elif`), and a human types `elif`. Only reached when nothing
	// matched exactly, so it never shadows a precise binding.
	folded := matchNames(func(n string) bool { return strings.EqualFold(n, name) })
	if len(folded) > 0 {
		return unique(folded)
	}
	return Agent{}, false
}

// Binding resolves an agent nickname to its tool and model entries. It is
// the bridge from a name a human typed to the two assets that make the
// agent runnable. A dangling tool or model is reported, never silently
// dropped: an agent whose halves do not resolve cannot be launched.
func (c *Catalog) Binding(nick string) (Agent, Tool, Model, error) {
	a, ok := c.Agent(nick)
	if !ok {
		return Agent{}, Tool{}, Model{}, fmt.Errorf("fleet: no agent %q", nick)
	}
	t, ok := c.Tool(a.Tool)
	if !ok {
		return a, Tool{}, Model{}, fmt.Errorf("fleet: agent %q names tool %q, which is not in the catalog", nick, a.Tool)
	}
	m, ok := c.Model(a.Model)
	if !ok {
		return a, t, Model{}, fmt.Errorf("fleet: agent %q names model %q, which is not in the catalog", nick, a.Model)
	}
	return a, t, m, nil
}

// AliasCollision reports a name claimed by two entries of the same kind.
type AliasCollision struct {
	Kind  string
	Name  string
	Holds []string // canonical names of the entries claiming it
}

func (a AliasCollision) Error() string {
	return fmt.Sprintf("fleet: %s name %q is claimed by %s", a.Kind, a.Name, strings.Join(a.Holds, " and "))
}

// CheckAliases reports names claimed by more than one entry of the same
// kind. Aliasing is free — `007` and `smarty` may both name one agent —
// but one name may never mean two things, or `whois` would have to guess.
func (c *Catalog) CheckAliases() []AliasCollision {
	var out []AliasCollision

	tools, _ := c.Tools(true)
	tn := make([][]string, 0, len(tools))
	for _, t := range tools {
		tn = append(tn, t.Names())
	}
	out = append(out, CheckAliasEntries(KindTool, tn)...)

	models, _ := c.Models()
	mn := make([][]string, 0, len(models))
	for _, m := range models {
		mn = append(mn, m.Names())
	}
	out = append(out, CheckAliasEntries(KindModel, mn)...)

	agents, _ := c.Agents()
	an := make([][]string, 0, len(agents))
	for _, a := range agents {
		an = append(an, a.Names())
	}
	out = append(out, CheckAliasEntries(KindAgent, an)...)

	return out
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// DefaultRoot is the parent of every noun's local store. $BASHY_FLEET_DIR
// overrides it; each noun may be redirected individually (see NounDir).
func DefaultRoot() string {
	if d := os.Getenv("BASHY_FLEET_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".bashy", "fleet")
	}
	return filepath.Join(home, ".config", "bashy")
}

// sourceWarnings surfaces a source's deferred warnings; Sources without
// any report nothing.
func SourceWarnings(src assetring.Source) []error {
	if w, ok := src.(interface{ Warnings() []error }); ok {
		return w.Warnings()
	}
	return nil
}

// Hooks connects the core catalog to fleet services owned by its embedding
// package. A standalone catalog uses its own local and shared record stores.
type Hooks struct {
	Owner           any
	NounDir         func(root, noun string) string
	SharedDirs      func(noun string) []string
	Overlay         func(noun string) bool
	Baseline, Cloud func(noun string) []assetring.Source
	WrapSource      func(assetring.Source, string) assetring.Source

	MemoTools          func(string, func() ([]Tool, []error)) ([]Tool, []error)
	MemoModels         func(func() ([]Model, []error)) ([]Model, []error)
	MemoAgents         func(func() ([]Agent, []error)) ([]Agent, []error)
	ValidateTool       func(Tool, []error) []error
	DecorateModels     func([]Model)
	DecorateAgents     func([]Agent, []Model)
	ValidateAgent      func(Agent) error
	ValidateModelUsage func([]UsageProbe) error
	ResolveHost        func(string) (ref.Node, error)
	CloudSkillsDir     func() string
	Record             func(noun string) *RecordSpec
	Lookup             func(kind, name string) (string, bool)
	Installer          CommandInstaller
	GuardExisting      func(context.Context, string, string, bool) error
	WriteSchema        func(io.Writer, string, bool) error
	ToolShowWarning    func(*cobra.Command, Tool)
}

func WithHooks(h Hooks) Option { return func(c *Config) { c.hooks = h } }

func New(opts ...Option) *Catalog {
	cfg := Config{root: DefaultRoot()}
	for _, o := range opts {
		o(&cfg)
	}
	return &Catalog{cfg: cfg}
}

// Owner returns the catalog extension's state for its optional record adapters.
func (c *Catalog) Owner() any { return c.cfg.hooks.Owner }

func (c *Catalog) Sources(noun string) []assetring.Source {
	h := c.cfg.hooks
	var out []assetring.Source
	if h.Baseline != nil {
		out = append(out, h.Baseline(noun)...)
	}
	wrap := func(dir string, ring assetring.Ring) assetring.Source {
		src := assetring.FileDir(dir, ring, ext)
		if h.WrapSource != nil {
			return h.WrapSource(src, dir)
		}
		return src
	}
	for _, dir := range c.sharedDirs(noun) {
		out = append(out, wrap(dir, assetring.RingShared))
	}
	out = append(out, c.cfg.shared[noun]...)
	if h.Cloud != nil {
		out = append(out, h.Cloud(noun)...)
	}
	if !c.cfg.noLocal {
		local := wrap(c.NounDir(noun), assetring.RingLocal)
		overlays := noun == dirTools || noun == dirModels || noun == dirAgents || noun == dirCommands
		if h.Overlay != nil {
			overlays = h.Overlay(noun)
		}
		if overlays {
			local = overlaySource{Source: local, lower: append([]assetring.Source(nil), out...), noun: noun}
		}
		out = append(out, local)
	}
	return out
}

func coreNounDir(root, noun string) string {
	if env := coreNounEnv(noun); env != "" {
		if dir := os.Getenv("BASHY_" + env + "_DIR"); dir != "" {
			return dir
		}
	}
	return filepath.Join(root, noun)
}

func coreNounEnv(noun string) string {
	switch noun {
	case dirTools, dirModels, dirAgents, dirCommands:
		return strings.ToUpper(noun)
	}
	return ""
}

func (c *Catalog) sharedDirs(noun string) []string {
	if f := c.cfg.hooks.SharedDirs; f != nil {
		return f(noun)
	}
	if env := coreNounEnv(noun); env != "" {
		return filepath.SplitList(os.Getenv("BASHY_" + env + "_PATH"))
	}
	return nil
}

func (c *Catalog) parseModel(name string, body []byte, src assetring.Source) (Model, error) {
	return ParseModelWithUsageValidation(name, body, src, c.cfg.hooks.ValidateModelUsage)
}
func CheckAliasEntries(kind string, entries [][]string) []AliasCollision {
	var out []AliasCollision
	holders := map[string][]string{}
	for _, ns := range entries {
		if len(ns) == 0 {
			continue
		}
		canon := ns[0]
		for _, n := range ns {
			holders[n] = append(holders[n], canon)
		}
	}
	for _, n := range SortedKeys(holders) {
		if h := dedupe(holders[n]); len(h) > 1 {
			out = append(out, AliasCollision{Kind: kind, Name: n, Holds: h})
		}
	}
	return out
}

const (
	ext         = ".yaml"
	dirTools    = "tools"
	dirModels   = "models"
	dirAgents   = "agents"
	dirCommands = "commands"
	dirSkills   = "skills"
)
