package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/qiangli/yoke/pkg/core/assetring"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// This file is the generic half of the kind table's write surface: `show`,
// `add` and `set` are built once, from a kind's RecordSpec, instead of once
// per noun. A kind declares what truly differs — its typed flags, how it is
// read, parsed and saved, what it echoes after a write — and nothing else.

// aliasPath is the record path every kind's alias list lives at.
const aliasPath = "aliases"

type flagRole int

const (
	// roleRecord flags write a field of the record. Giving one makes `add`
	// build the record from flags instead of importing a file.
	roleRecord flagRole = iota
	// roleFinish flags run on every record `add` saves — from flags or from
	// a file, given or not — after every other edit.
	roleFinish
)

// KindFlag is one typed flag of a kind's `add` / `set`. Add and Set are the
// help text on each verb; empty means the verb does not carry the flag.
type KindFlag struct {
	Name string
	Path string // record path the flag writes: what `set` records in an overlay
	Add  string
	Set  string
	Role flagRole
	bind func(fs *pflag.FlagSet, help string) func(rec any) error
}

func (f KindFlag) Finish() KindFlag {
	f.Role = roleFinish
	return f
}

func RecFlag[T, V any](name, path, add, set string, define func(fs *pflag.FlagSet, p *V, name, help string), apply func(*T, V) error) KindFlag {
	return KindFlag{Name: name, Path: path, Add: add, Set: set,
		bind: func(fs *pflag.FlagSet, help string) func(any) error {
			var v V
			define(fs, &v, name, help)
			return func(rec any) error { return apply(rec.(*T), v) }
		}}
}

func DefineString(fs *pflag.FlagSet, p *string, n, h string) { fs.StringVar(p, n, "", h) }

func StrFlag[T any](name, path, add, set string, field func(*T) *string) KindFlag {
	return RecFlag(name, path, add, set, DefineString,
		func(r *T, v string) error { *field(r) = v; return nil })
}

func IntFlag[T any](name, path, add, set string, field func(*T) *int) KindFlag {
	return RecFlag(name, path, add, set,
		func(fs *pflag.FlagSet, p *int, n, h string) { fs.IntVar(p, n, 0, h) },
		func(r *T, v int) error { *field(r) = v; return nil })
}

func Int64Flag[T any](name, path, add, set string, field func(*T) *int64) KindFlag {
	return RecFlag(name, path, add, set,
		func(fs *pflag.FlagSet, p *int64, n, h string) { fs.Int64Var(p, n, 0, h) },
		func(r *T, v int64) error { *field(r) = v; return nil })
}

func FloatFlag[T any](name, path, add, set string, field func(*T) *float64) KindFlag {
	return RecFlag(name, path, add, set,
		func(fs *pflag.FlagSet, p *float64, n, h string) { fs.Float64Var(p, n, 0, h) },
		func(r *T, v float64) error { *field(r) = v; return nil })
}

func BoolFlag[T any](name, path, add, set string, field func(*T) *bool) KindFlag {
	return RecFlag(name, path, add, set,
		func(fs *pflag.FlagSet, p *bool, n, h string) { fs.BoolVar(p, n, false, h) },
		func(r *T, v bool) error { *field(r) = v; return nil })
}

func ListFlag[T any](name, path, add, set string, apply func(*T, []string) error) KindFlag {
	return RecFlag(name, path, add, set,
		func(fs *pflag.FlagSet, p *[]string, n, h string) { fs.StringArrayVar(p, n, nil, h) },
		apply)
}

// VerbDoc is a verb's help. Use defaults per verb when empty.
type VerbDoc struct {
	Use, Short, Long, Example string
	Aliases                   []string // other spellings of the verb
}

// AliasDoc is the help of the alias flags. Add is the `add --alias` text;
// empty means `add` has no such flag (the kind's aliases come from a file or
// --set). AddAlias and RmAlias are the `set` flags.
type AliasDoc struct {
	Add, AddAlias, RmAlias string
}

// TypedRecord is a kind's write surface over its entry type T. NewRecordSpec
// erases T so the generic verbs and the kind table never name it.
type TypedRecord[T any] struct {
	Get     func(*Catalog, string) (T, bool)
	Name    func(*T) *string
	Ring    func(T) assetring.Ring
	Aliases func(*T) *[]string // nil: the kind has no alias list
	// Claims lists the names a record must own besides its canonical one.
	// Default: its aliases.
	Claims func(T) []string
	// Parse reads a document into one or more records (an agent file holds
	// several). fallback names a record whose document carries no name.
	Parse func(fallback string, body []byte) ([]T, error)
	Save  func(*Catalog, T) error

	ShowShort, ShowLong string
	// Summary renders the human view `show` prints by default; nil means the
	// record's YAML. YAMLBlob maps a record to the document `--yaml` prints
	// (agents are stored in an envelope); nil means the record itself.
	Summary func(cmd *cobra.Command, c *Catalog, rec T) error
	// ShowFlags registers extra `show` flags a Summary may read.
	ShowFlags func(*cobra.Command)
	YAMLBlob  func(T) any

	AddDoc, SetDoc VerbDoc
	Flags          []KindFlag
	AliasDoc       AliasDoc
	// NameFlag is the help of `add --name`, which stores an imported
	// document under another name. Empty: no such flag.
	NameFlag string
	// AddCheck refuses a flag-built record that is missing what the kind
	// cannot do without. It does not run when --set is given.
	AddCheck func(T) error
	// Saved echoes a completed write; set is false for add.
	Saved func(cmd *cobra.Command, c *Catalog, rec T, set bool) error
	// BeforeAdd vets a record `add` is about to save, with the command (for
	// flags AddFlags binds) and the catalog (for cross-entry rules such as
	// binding to retired entries); nil: no extra rule.
	BeforeAdd func(cmd *cobra.Command, c *Catalog, rec T) error
	// AddFlags binds the extra flags BeforeAdd reads onto `add`.
	AddFlags func(*cobra.Command)
	// Check vets a record a sparse overlay is about to be written for: the
	// rules Save enforces on a whole record, which an overlay would
	// otherwise bypass. Nil: parsing the merged document is enough.
	Check func(*Catalog, T) error
	// ForceDoc is the help of `--force`; empty means the generic text.
	ForceDoc string
	// FileFlag gives `add` a -f/--file FILE|- spelling of the document
	// import, kubectl-style, in place of the positional path.
	FileFlag bool
	// Optional returns a shipped-but-not-seeded document by name, which
	// `add --optional NAME` imports exactly as -f would. Nil: no such flag.
	Optional func(name string) ([]byte, error)
}

// RecordSpec is TypedRecord with T erased; every rec is a *T.
type RecordSpec struct {
	get       func(*Catalog, string) (any, bool)
	clone     func(any) any
	value     func(any) any
	name      func(any) *string
	ring      func(any) assetring.Ring
	aliases   func(any) *[]string
	claims    func(any) []string
	parse     func(string, []byte) ([]any, error)
	save      func(*Catalog, any) error
	saveValue func(*Catalog, any) error // save of a T by value
	blank     func(string) any
	addCheck  func(any) error
	saved     func(*cobra.Command, *Catalog, any, bool) error
	beforeAdd func(*cobra.Command, *Catalog, any) error
	addFlags  func(*cobra.Command)
	check     func(*Catalog, any) error
	forceDoc  string
	summary   func(*cobra.Command, *Catalog, any) error
	showFlags func(*cobra.Command)
	yamlBlob  func(any) any
	showShort string
	showLong  string
	addDoc    VerbDoc
	setDoc    VerbDoc
	flags     []KindFlag
	AliasDoc  AliasDoc
	nameFlag  string
	fileFlag  bool
	optional  func(string) ([]byte, error)
}

func NewRecordSpec[T any](t TypedRecord[T]) *RecordSpec {
	r := &RecordSpec{
		get: func(c *Catalog, name string) (any, bool) {
			v, ok := t.Get(c, name)
			return &v, ok
		},
		clone: func(rec any) any { v := *rec.(*T); return &v },
		value: func(rec any) any { return *rec.(*T) },
		name:  func(rec any) *string { return t.Name(rec.(*T)) },
		ring:  func(rec any) assetring.Ring { return t.Ring(*rec.(*T)) },
		parse: func(fallback string, body []byte) ([]any, error) {
			vs, err := t.Parse(fallback, body)
			out := make([]any, len(vs))
			for i := range vs {
				out[i] = &vs[i]
			}
			return out, err
		},
		save:      func(c *Catalog, rec any) error { return t.Save(c, *rec.(*T)) },
		saveValue: func(c *Catalog, v any) error { return t.Save(c, v.(T)) },
		blank: func(name string) any {
			v := new(T)
			*t.Name(v) = name
			return v
		},
		showShort: t.ShowShort, showLong: t.ShowLong, showFlags: t.ShowFlags,
		addDoc: t.AddDoc, setDoc: t.SetDoc,
		flags: t.Flags, AliasDoc: t.AliasDoc, nameFlag: t.NameFlag,
		fileFlag: t.FileFlag, optional: t.Optional,
	}
	if t.Aliases != nil {
		r.aliases = func(rec any) *[]string { return t.Aliases(rec.(*T)) }
	}
	r.claims = func(rec any) []string {
		if t.Claims != nil {
			return t.Claims(*rec.(*T))
		}
		if t.Aliases == nil {
			return nil
		}
		return *t.Aliases(rec.(*T))
	}
	if t.AddCheck != nil {
		r.addCheck = func(rec any) error { return t.AddCheck(*rec.(*T)) }
	}
	if t.BeforeAdd != nil {
		r.beforeAdd = func(cmd *cobra.Command, c *Catalog, rec any) error { return t.BeforeAdd(cmd, c, *rec.(*T)) }
	}
	r.addFlags = t.AddFlags
	r.forceDoc = t.ForceDoc
	if t.Check != nil {
		r.check = func(c *Catalog, rec any) error { return t.Check(c, *rec.(*T)) }
	}
	if t.Saved != nil {
		r.saved = func(cmd *cobra.Command, c *Catalog, rec any, set bool) error {
			return t.Saved(cmd, c, *rec.(*T), set)
		}
	}
	if t.Summary != nil {
		r.summary = func(cmd *cobra.Command, c *Catalog, rec any) error {
			return t.Summary(cmd, c, *rec.(*T))
		}
	}
	if t.YAMLBlob != nil {
		r.yamlBlob = func(rec any) any { return t.YAMLBlob(*rec.(*T)) }
	}
	return r
}

type boundFlag struct {
	KindFlag
	apply func(rec any) error
}

// bindFlags registers the kind's flags that the verb carries.
func bindFlags(c *cobra.Command, flags []KindFlag, set bool) []boundFlag {
	var out []boundFlag
	for _, f := range flags {
		help := f.Add
		if set {
			help = f.Set
		}
		if help == "" {
			continue
		}
		out = append(out, boundFlag{KindFlag: f, apply: f.bind(c.Flags(), help)})
	}
	return out
}

// applyGiven writes every record flag the caller gave onto rec.
func applyGiven(cmd *cobra.Command, bound []boundFlag, rec any) error {
	for _, b := range bound {
		if b.Role == roleRecord && cmd.Flags().Changed(b.Name) {
			if err := b.apply(rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyFinish(bound []boundFlag, rec any) error {
	for _, b := range bound {
		if b.Role == roleFinish {
			if err := b.apply(rec); err != nil {
				return err
			}
		}
	}
	return nil
}

func recordFlagGiven(cmd *cobra.Command, bound []boundFlag, paths pathFlags) bool {
	if len(paths.set) > 0 || len(paths.unset) > 0 || cmd.Flags().Changed("alias") {
		return true
	}
	for _, b := range bound {
		if b.Role == roleRecord && cmd.Flags().Changed(b.Name) {
			return true
		}
	}
	return false
}

func (r *RecordSpec) forceHelp() string {
	if r.forceDoc != "" {
		return r.forceDoc
	}
	return "take a name that already belongs to another entry"
}

func (r *RecordSpec) usage(d VerbDoc, verb string) *cobra.Command {
	use := d.Use
	if use == "" {
		use = verb + " <name>"
	}
	return &cobra.Command{
		Use: use, Short: d.Short, Long: d.Long, Example: d.Example, Aliases: d.Aliases,
		Args:          cobra.ExactArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

// newShow builds a kind's `show`: the record as YAML (--yaml), JSON, one
// dotted --field, or the kind's own human summary when it declares one.
func NewShow(kind string, r *RecordSpec, open func() *Catalog) *cobra.Command {
	var asJSON, asYAML bool
	var field string
	c := r.usage(VerbDoc{Short: r.showShort, Long: r.showLong}, "show")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if err := checkFormat(asJSON, asYAML); err != nil {
			return err
		}
		cat := open()
		rec, ok := r.get(cat, args[0])
		if !ok {
			return fmt.Errorf("fleet: no %s %q", kind, args[0])
		}
		if kind == KindTool && field == "" {
			if t, ok := rec.(*Tool); ok {
				if f := cat.cfg.hooks.ToolShowWarning; f != nil {
					f(cmd, *t)
				}
			}
		}
		val := r.value(rec)
		switch {
		case field != "":
			if err := emitField(cmd.OutOrStdout(), val, kind, field, asJSON); err != nil {
				return cat.reportPathError(cmd, kind, err)
			}
			return nil
		case asJSON:
			return Emit(cmd.OutOrStdout(), val, true)
		case r.summary != nil && !asYAML:
			return r.summary(cmd, cat, rec)
		case r.yamlBlob != nil:
			return Emit(cmd.OutOrStdout(), r.yamlBlob(rec), false)
		}
		return Emit(cmd.OutOrStdout(), val, false)
	}
	jsonHelp, yamlHelp := "emit JSON instead of the canonical YAML", "emit the canonical YAML asset blob (the default)"
	if r.summary != nil {
		jsonHelp, yamlHelp = "emit JSON instead of a summary", "emit the canonical YAML asset blob"
	}
	c.Flags().BoolVar(&asJSON, "json", false, jsonHelp)
	c.Flags().BoolVar(&asYAML, "yaml", false, yamlHelp)
	c.Flags().StringVar(&field, "field", "", "print one dotted path")
	if r.showFlags != nil {
		r.showFlags(c)
	}
	return c
}

func claimRecord(cat *Catalog, kind string, r *RecordSpec, rec any, force bool) error {
	return cat.ClaimName(kind, *r.name(rec), r.claims(rec), force)
}

// newAdd builds a kind's `add`: a record from typed flags and --set paths on a
// blank one — starting from the lower-ring entry of the same name, so that
// unmentioned fields inherit — or a document imported from a file or stdin.
func NewAdd(kind string, r *RecordSpec, open func() *Catalog) *cobra.Command {
	var force bool
	var name string
	var aliases []string
	var paths pathFlags
	var file, optional string
	c := r.usage(r.addDoc, "add")
	if r.fileFlag {
		c.Args = func(cmd *cobra.Command, args []string) error {
			if file != "" || optional != "" {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		}
		c.Flags().StringVarP(&file, "file", "f", "", "import the document in FILE (- = stdin)")
	}
	if r.optional != nil {
		c.Flags().StringVar(&optional, "optional", "", "import the shipped optional "+kind+" NAME (as -f would)")
		c.MarkFlagsMutuallyExclusive("file", "optional")
	}
	bound := bindFlags(c, r.flags, false)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		cat := open()
		if optional != "" {
			return addOptional(cmd, cat, kind, r, optional, name, paths, force)
		}
		fileImport := file != ""
		var arg string
		if file != "" {
			arg = file
		} else {
			arg = args[0]
		}
		var recs []any
		if file != "" || LooksLikePath(arg) && !recordFlagGiven(cmd, bound, paths) {
			fallback := baseName(arg)
			if name != "" {
				fallback = name
			}
			data, err := readSource(arg, cmd.InOrStdin())
			if err != nil {
				return err
			}
			if recs, err = r.parse(fallback, data); err != nil {
				return err
			}
			if name != "" {
				for _, rec := range recs {
					*r.name(rec) = name
				}
			}
		} else {
			rec, err := r.build(cmd, cat, kind, arg, bound, aliases, paths)
			if err != nil {
				return err
			}
			recs = []any{rec}
		}
		for _, rec := range recs {
			if err := applyFinish(bound, rec); err != nil {
				return err
			}
			// -f is the declarative import/upsert form: piping `show --yaml`
			// back into `add -f -` must reproduce the record without requiring
			// an extra force flag. Live claims are still checked below.
			if err := claimRecord(cat, kind, r, rec, force || fileImport); err != nil {
				return err
			}
			if r.beforeAdd != nil {
				if err := r.beforeAdd(cmd, cat, rec); err != nil {
					return err
				}
			}
			// Replacing an existing entry rewrites someone's asset: a live
			// claim held by someone else refuses first, unchanged. Minting
			// a new name passes untouched.
			if err := cat.guardExisting(cmd.Context(), kind, *r.name(rec), true); err != nil {
				return err
			}
			if err := r.save(cat, rec); err != nil {
				return err
			}
			if r.saved != nil {
				if err := r.saved(cmd, cat, rec, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	c.Flags().BoolVar(&force, "force", false, r.forceHelp())
	if r.addFlags != nil {
		r.addFlags(c)
	}
	if r.nameFlag != "" {
		c.Flags().StringVar(&name, "name", "", r.nameFlag)
	}
	if r.AliasDoc.Add != "" {
		c.Flags().StringArrayVar(&aliases, "alias", nil, r.AliasDoc.Add)
	}
	paths.bind(c)
	return c
}

// addOptional imports a shipped optional document through the -f path: same
// parse, same --name and --set/--unset, same claim, guard and validating save.
// Re-adding an identical record is a no-op; replacing a different existing
// one needs --force.
func addOptional(cmd *cobra.Command, cat *Catalog, kind string, r *RecordSpec, optional, name string, paths pathFlags, force bool) error {
	data, err := r.optional(optional)
	if err != nil {
		return err
	}
	fallback := optional
	if name != "" {
		fallback = name
	}
	recs, err := r.parse(fallback, data)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		if name != "" {
			*r.name(rec) = name
		}
		if err := cat.applyPathFlags(cmd, kind, rec, paths); err != nil {
			return err
		}
		n := *r.name(rec)
		if old, ok := r.get(cat, n); ok && *r.name(old) == n {
			same, err := sameRecord(r.value(old), r.value(rec))
			if err != nil {
				return err
			}
			if same {
				fmt.Fprintf(cmd.OutOrStdout(), "%s unchanged\n", n)
				continue
			}
			if !force {
				return fmt.Errorf("fleet: %s %q already exists and differs from optional %q; pass --force to replace it", kind, n, optional)
			}
		}
		if err := claimRecord(cat, kind, r, rec, true); err != nil {
			return err
		}
		if r.beforeAdd != nil {
			if err := r.beforeAdd(cmd, cat, rec); err != nil {
				return err
			}
		}
		if err := cat.guardExisting(cmd.Context(), kind, n, true); err != nil {
			return err
		}
		if err := r.save(cat, rec); err != nil {
			return err
		}
		if r.saved != nil {
			if err := r.saved(cmd, cat, rec, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// sameRecord compares two records by their canonical YAML.
func sameRecord(a, b any) (bool, error) {
	x, err := Marshal(a)
	if err != nil {
		return false, err
	}
	y, err := Marshal(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(x, y), nil
}

// build makes the record a flag-built `add` saves.
func (r *RecordSpec) build(cmd *cobra.Command, cat *Catalog, kind, name string, bound []boundFlag, aliases []string, paths pathFlags) (any, error) {
	given := func(rec any) error {
		if err := applyGiven(cmd, bound, rec); err != nil {
			return err
		}
		if cmd.Flags().Changed("alias") && r.aliases != nil {
			al := r.aliases(rec)
			*al = MergeAliases(*al, aliases, nil)
		}
		return nil
	}
	rec := r.blank(name)
	if err := given(rec); err != nil {
		return nil, err
	}
	if len(paths.set) == 0 && r.addCheck != nil {
		if err := r.addCheck(rec); err != nil {
			return nil, err
		}
	}
	if seed, ok := r.get(cat, name); ok && *r.name(seed) == name && r.ring(seed) != RingLocal() {
		// A flag-built mint over a seed starts from the seed, so unmentioned
		// fields inherit instead of nulling out of the sparse overlay
		// (story #1178). Minting under a name that only aliases a seed still
		// refuses in ClaimName.
		if err := given(seed); err != nil {
			return nil, err
		}
		rec = seed
	}
	if err := cat.applyPathFlags(cmd, kind, rec, paths); err != nil {
		return nil, err
	}
	return rec, nil
}

// newSet builds a kind's `set`: typed flags and --set / --unset paths applied
// to the current entry. An entry from a lower ring gains a sparse local
// overlay; the lower ring is left unchanged.
func NewSet(kind, noun string, r *RecordSpec, open func() *Catalog) *cobra.Command {
	var force bool
	var addAlias, rmAlias []string
	var paths pathFlags
	c := r.usage(r.setDoc, "set")
	bound := bindFlags(c, r.flags, true)
	overlayPaths := map[string]string{}
	for _, b := range bound {
		if b.Path != "" {
			overlayPaths[b.Name] = b.Path
		}
	}
	if r.aliases != nil {
		overlayPaths["add-alias"], overlayPaths["rm-alias"] = aliasPath, aliasPath
	}
	c.RunE = func(cmd *cobra.Command, args []string) error {
		cat := open()
		rec, ok := r.get(cat, args[0])
		if !ok {
			return fmt.Errorf("fleet: no %s %q", kind, args[0])
		}
		canon := *r.name(rec)
		// The entry exists, so this write rewrites it: a live claim held by
		// someone else refuses first, unchanged.
		if err := cat.guardExisting(cmd.Context(), kind, canon, false); err != nil {
			return err
		}
		from := r.ring(rec)
		before := r.clone(rec)
		if err := applyGiven(cmd, bound, rec); err != nil {
			return err
		}
		if r.aliases != nil {
			al := r.aliases(rec)
			*al = MergeAliases(*al, addAlias, rmAlias)
		}
		if err := cat.applyPathFlags(cmd, kind, rec, paths); err != nil {
			return err
		}
		if err := claimRecord(cat, kind, r, rec, force); err != nil {
			return err
		}
		n := *r.name(rec)
		if err := cat.SaveChanged(noun, n, r.value(before), r.value(rec), changedOverlayPaths(cmd, paths, overlayPaths)); err != nil {
			return err
		}
		if from != RingLocal() {
			fmt.Fprintf(cmd.ErrOrStderr(), "note: overlaid %s from the %s ring in the local store\n", n, from)
		}
		if r.saved != nil {
			return r.saved(cmd, cat, rec, true)
		}
		return nil
	}
	c.Flags().BoolVar(&force, "force", false, r.forceHelp())
	if r.aliases != nil {
		c.Flags().StringArrayVar(&addAlias, "add-alias", nil, r.AliasDoc.AddAlias)
		c.Flags().StringArrayVar(&rmAlias, "rm-alias", nil, r.AliasDoc.RmAlias)
	}
	paths.bind(c)
	return c
}

func changedOverlayPaths(cmd *cobra.Command, paths pathFlags, flags map[string]string) []string {
	var out []string
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if path := flags[f.Name]; path != "" {
			out = append(out, path)
		}
	})
	for _, s := range paths.set {
		if p, _, ok := strings.Cut(s, "="); ok {
			out = append(out, p)
		}
	}
	out = append(out, paths.unset...)
	return out
}

type pathFlags struct {
	set   []string
	unset []string
}

func (f *pathFlags) bind(c *cobra.Command) {
	c.Flags().StringArrayVar(&f.set, "set", nil, "set a dotted path as <path>=<value> (repeatable)")
	c.Flags().StringArrayVar(&f.unset, "unset", nil, "clear a dotted path (repeatable)")
}

func (c *Catalog) applyPathFlags(cmd *cobra.Command, noun string, record any, flags pathFlags) error {
	if _, agent := record.(*Agent); agent {
		for _, field := range append(append([]string{}, flags.set...), flags.unset...) {
			key, _, _ := strings.Cut(field, "=")
			switch strings.Split(key, ".")[0] {
			case "id", "previous_names", "name":
				return fmt.Errorf("fleet: member id and name history are fixed; use agent rename MEMBER NEW-NAME")
			}
		}
	}
	if err := EditPaths(noun, record, flags.set, flags.unset); err != nil {
		return c.reportPathError(cmd, noun, err)
	}
	return nil
}

func (c *Catalog) reportPathError(cmd *cobra.Command, noun string, err error) error {
	var unknown *unknownPathError
	if errors.As(err, &unknown) && c.cfg.hooks.WriteSchema != nil {
		if writeErr := c.cfg.hooks.WriteSchema(cmd.ErrOrStderr(), noun, false); writeErr != nil {
			return writeErr
		}
	}
	return err
}

// checkFormat rejects asking for two output formats at once, rather than
// silently letting one win.
func checkFormat(asJSON, asYAML bool) error {
	if asJSON && asYAML {
		return fmt.Errorf("fleet: --json and --yaml are mutually exclusive")
	}
	return nil
}

func Emit(w io.Writer, v any, asJSON bool) error {
	if asJSON {
		return WriteJSON(w, v)
	}
	data, err := Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func (r *RecordSpec) HasAliases() bool { return r.aliases != nil }

func (c *Catalog) guardExisting(ctx context.Context, kind, name string, sameName bool) error {
	if guard := c.cfg.hooks.GuardExisting; guard != nil {
		return guard(ctx, kind, name, sameName)
	}
	return nil
}

func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (r *RecordSpec) AliasesFor(c *Catalog, name string) []string {
	if r.aliases == nil {
		return nil
	}
	record, ok := r.get(c, name)
	if !ok {
		return nil
	}
	return append([]string(nil), (*r.aliases(record))...)
}
