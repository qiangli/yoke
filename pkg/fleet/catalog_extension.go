package fleet

import (
	"context"
	"io/fs"
	"time"

	"github.com/qiangli/yoke/pkg/assetring"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/qiangli/yoke/pkg/ref"
)

// LiveProbe launches an agent on a trivial prompt and reports whether it can
// actually speak.
//
// It is INJECTED rather than implemented here, and the reason is the import
// graph: launching an agent means pkg/chat, and chat reads this registry. So the
// registry declares the hole and the binary fills it (see WithLiveProbe).
//
// Plain strings, deliberately: the status vocabulary belongs to pkg/agentctl,
// which also imports this package. Naming its type here would close the cycle.
type LiveProbe func(ctx context.Context, agent string, timeout time.Duration) (status, note string, ok bool)

// ContextCloner initializes a clone's identity and optionally copies the
// parent's conversation context as of now. Fresh is true for --fresh: identity
// state such as inbox cursors must still be initialized, but history must not
// be copied.
//
// INJECTED, for the same import-graph reason as LiveProbe: knowing where an
// agent's store lives means pkg/chat + pkg/agentlaunch, and both read this
// registry. The registry declares the hole; the binary fills it.
//
// It returns a NOTE describing what actually happened, and that return is the
// point. Only a tool whose store bashy relocates can have its context copied;
// for every other tool the clone starts fresh, and the caller must be able to
// say which of the two it got. A clone that reports inherited context it did
// not inherit is the same class of lie as an agent answering from another
// task's history — the failure this whole model exists to prevent.
type ContextCloner func(parent, clone Agent, fresh bool) (note string, err error)

// WithContextCloner supplies the initializer/copier `agents clone` uses.
// Without it, cloning still mints the record and says plainly that the clone
// starts fresh.
func WithContextCloner(f ContextCloner) Option { return func(c *Config) { c.contextCloner = f } }

// WithLiveProbe supplies the launcher `agents verify --live` uses.
//
// Without it, --live refuses rather than quietly falling back to the structural
// check. A verification that silently checked something weaker than it claimed
// would be the exact failure it exists to prevent: a dead binding that looks
// verified.
func WithLiveProbe(p LiveProbe) Option { return func(c *Config) { c.liveProbe = p } }

// LiveProbeAgent launches an agent and reports what happened. Reports !ok when no
// probe is wired: a caller must be able to tell "not verified" from "verified OK".
func (c *Catalog) LiveProbeAgent(ctx context.Context, name string, timeout time.Duration) (Check, bool) {
	chk := Check{Kind: KindAgent, Name: name}
	if c.cfg.liveProbe == nil {
		return chk, false
	}
	// A dangling binding cannot be launched, and saying "it did not answer" would
	// bury the actual reason under a symptom.
	if _, _, _, err := c.Binding(name); err != nil {
		chk.Reason = err.Error()
		return chk, true
	}
	status, note, ok := c.cfg.liveProbe(ctx, name, timeout)
	chk.OK = ok
	chk.Reason = status
	chk.Detail = note
	return chk, true
}

// People returns every human principal, handle-sorted.
func (c *Catalog) People() ([]Person, []error) {
	var errs []error
	cat := &assetring.Catalog[Person]{
		Sources: c.Sources(dirPeople),
		Parse: func(n string, b []byte, s assetring.Source) Person {
			errs = append(errs, sourceWarnings(s)...)
			p, err := ParsePerson(n, b, s)
			if err != nil {
				errs = append(errs, parseErr{Name: n, Err: err})
				return Person{Handle: n, Ring: s.Ring()}
			}
			return p
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	out := make([]Person, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Entry)
	}
	return out, errs
}

// Person resolves a human by handle or alias.
func (c *Catalog) Person(name string) (Person, bool) {
	people, _ := c.People()
	for _, p := range people {
		for _, n := range p.Names() {
			if n == name {
				return p, true
			}
		}
	}
	return Person{}, false
}

// Config assembles the rings a Catalog reads. Build one with New.
type Config struct {
	root    string
	rootSet bool                          // root came from WithRoot, not the environment
	shared  map[string][]assetring.Source // noun → extra read-only sources
	baseFS  fs.FS                         // embedded baseline (nil = the compiled-in one)
	noLocal bool
	noCloud bool
	alone   bool // the baseline by itself: no shared folders, seeds always on

	liveProbe       LiveProbe
	contextCloner   ContextCloner
	reservedName    ReservedName
	commandProbe    CommandProbe
	appValidate     AppValidator
	upgradeResolve  upgradeResolver
	upgradeEnsure   upgradeEnsurer
	upgradeApproval upgradeApprover
	upgradeFeedback upgradeFeedback
}

// Option configures a Catalog.
type Option func(*Config)

// ReservedName reports whether a command name is already taken by something
// the embedding shell ships — a builtin, an applet, a front-door verb, a
// managed external, an alias, a skill — and by what. INJECTED for the usual
// reason: only the binary knows its whole command surface, and this package
// must not import it. Without it `commands add` checks only the ring itself.
type ReservedName = corefleet.ReservedName

// CommandProbe is an extra per-record check the binary can wire into
// `commands verify` — a script body's syntax, say — beyond what this package
// can see. Reports !ok with a reason; a nil probe skips nothing silently
// (verify says the probe is unwired).
type CommandProbe = corefleet.CommandProbe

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

// WithBaselineFS replaces the compiled-in baseline. Tests use it to pin a
// catalog to a known world.
func WithBaselineFS(fsys fs.FS) Option { return func(c *Config) { c.baseFS = fsys } }

// WithoutLocalStore drops the host-local ring. Tests use it to read the
// baseline without touching the developer's real store.
func WithoutLocalStore() Option { return func(c *Config) { c.noLocal = true } }

// WithoutCloudOverlay drops the org-overlay ring.
func WithoutCloudOverlay() Option { return func(c *Config) { c.noCloud = true } }

// Catalog adds the optional fleet services to the core record catalog.
type Catalog struct {
	*corefleet.Catalog
	cfg  Config
	memo *catalogMemo
}

func New(opts ...Option) *Catalog {
	c := &Catalog{cfg: Config{root: DefaultRoot()}, memo: newCatalogMemo()}
	for _, opt := range opts {
		opt(&c.cfg)
	}
	coreOpts := []corefleet.Option{
		corefleet.WithReservedNames(c.cfg.reservedName),
		corefleet.WithCommandProbe(c.cfg.commandProbe),
		corefleet.WithHooks(c.hooks()),
	}
	if c.cfg.rootSet {
		coreOpts = append(coreOpts, corefleet.WithRoot(c.cfg.root))
	}
	if c.cfg.noLocal {
		coreOpts = append(coreOpts, corefleet.WithoutLocalStore())
	}
	for noun, sources := range c.cfg.shared {
		for _, src := range sources {
			coreOpts = append(coreOpts, corefleet.WithSource(noun, src))
		}
	}
	c.Catalog = corefleet.New(coreOpts...)
	return c
}

func (c *Catalog) hooks() corefleet.Hooks {
	return corefleet.Hooks{
		Owner:   c,
		NounDir: NounDir,
		SharedDirs: func(noun string) []string {
			if c.cfg.alone {
				return nil
			}
			return sharedDirs(noun)
		},
		Overlay:    func(noun string) bool { spec, _ := kindByDir(noun); return spec.Overlay },
		Baseline:   c.baselineSources,
		WrapSource: withBshRecords,
		Cloud: func(noun string) []assetring.Source {
			if c.cfg.noCloud {
				return nil
			}
			return cloudSources(c.cfg.root, noun)
		},
		MemoTools: func(key string, load func() ([]Tool, []error)) ([]Tool, []error) {
			return memoized(c, key, []string{dirTools}, load)
		},
		MemoModels: func(load func() ([]Model, []error)) ([]Model, []error) {
			return memoized(c, "models", []string{dirModels}, load)
		},
		MemoAgents: func(load func() ([]Agent, []error)) ([]Agent, []error) {
			return memoized(c, "agents", []string{dirAgents, dirModels, dirTools}, load)
		},
		ValidateTool: func(t Tool, errs []error) []error {
			cmdErrs, _ := ValidateCommands(t)
			errs = append(errs, cmdErrs...)
			if err := t.ValidateUsageSignals(); err != nil {
				errs = append(errs, err)
			}
			if err := t.ValidateAuth(); err != nil {
				errs = append(errs, err)
			}
			if err := ValidateManaged(t.CLI.Managed, t.Name); err != nil {
				errs = append(errs, err)
			}
			if err := ValidateACPAdapter(t); err != nil {
				errs = append(errs, err)
			}
			return errs
		},
		DecorateModels:     decorateModels,
		DecorateAgents:     decorateAgents,
		ValidateAgent:      ValidLadderEvidence,
		ValidateModelUsage: validateUsage,
		ResolveHost:        c.refHost,
		CloudSkillsDir: func() string {
			if c.cfg.noCloud {
				return ""
			}
			return CloudCacheRoot(c.cfg.root)
		},
		Record: func(noun string) *recordSpec { k, _ := kindByDir(noun); return k.Record },
		Lookup: func(kind, name string) (string, bool) {
			k, ok := kindByName(kind)
			if !ok || k.Lookup == nil {
				return "", false
			}
			return k.Lookup(c, name)
		},
		Installer: corefleet.InstallCommandFunc(EnsureCommand),
		GuardExisting: func(ctx context.Context, kind, name string, sameName bool) error {
			return guardExisting(ctx, c, kind, name, sameName)
		},
		WriteSchema:     writeSchema,
		ToolShowWarning: checkToolHelpersWarning,
	}
}

func (c *Catalog) baselineSources(noun string) []assetring.Source {
	base := c.cfg.baseFS
	if base == nil {
		base = baselineFS
	}
	if d, ok := c.downloadedBaseline(noun); ok {
		base = d
	}
	spec, _ := kindByDir(noun)
	seeded := spec.Seeded && (spec.Mechanism || c.cfg.alone || !seedsOff() || noun == dirTools)
	if sub, err := fs.Sub(base, baselineRoot+"/"+noun); err == nil && seeded {
		src := assetring.FileFS(sub, assetring.RingEmbedded, ext)
		if noun == dirTools && !c.cfg.alone && toolSeedsOff() {
			src = corefleet.BuiltinToolSource(src)
		}
		return []assetring.Source{src}
	}
	return nil
}

func RegisterRefs(g *ref.Registry, opts ...Option) { New(opts...).RegisterRefs(g) }

func init() {
	corefleet.RegisterRecordExtensions(corefleet.RecordExtensions{
		ToolMissingHelpers:   ToolMissingHelpers,
		ToolActive:           ToolActive,
		ModelActive:          ModelActive,
		ProvidesRole:         ProvidesRole,
		AcceptsJSON:          AcceptsJSON,
		UnverifiedManaged:    UnverifiedManaged,
		ValidateManaged:      ValidateManaged,
		ServiceBuildCheck:    ServiceBuildCheck,
		ManagedOverride:      ManagedOverride,
		ManagedBinaryPath:    ManagedBinaryPath,
		ManagedCached:        ManagedCached,
		ValidateAdapter:      ValidateAdapter,
		ValidateACPAdapter:   ValidateACPAdapter,
		AdapterPackageSpec:   AdapterPackageSpec,
		FailedEvent:          FailedEvent,
		FirstEventMatch:      FirstEventMatch,
		OutcomeDeclared:      OutcomeDeclared,
		ReadEventOutcome:     ReadEventOutcome,
		EventDeclared:        EventDeclared,
		MatchEvent:           MatchEvent,
		StreamsEvents:        StreamsEvents,
		EventsOnStdout:       EventsOnStdout,
		ReaderGlobDefaults:   ReaderGlobDefaults,
		CloneReaderPrefs:     CloneReaderPrefs,
		MergeReaderPrefs:     MergeReaderPrefs,
		ConservativeRating:   ConservativeRating,
		EstablishedRating:    EstablishedRating,
		LookupDutyRating:     LookupDutyRating,
		UsageRefreshDuration: UsageRefreshDuration,
		IsOffers:             IsOffers,
		Integrated:           Integrated,
		LookupToolCommand:    LookupToolCommand,
		DeclaredCommandNames: DeclaredCommandNames,
		ValidateCommands:     ValidateCommands,
		NeedsConfirmation:    NeedsConfirmation,
		ValidateUsageSignals: ValidateToolUsageSignals,
	})
}

func (c *Catalog) CheckAliases() []AliasCollision {
	out := c.Catalog.CheckAliases()
	people, _ := c.People()
	names := make([][]string, 0, len(people))
	for _, p := range people {
		names = append(names, p.Names())
	}
	return append(out, corefleet.CheckAliasEntries(KindPerson, names)...)
}
