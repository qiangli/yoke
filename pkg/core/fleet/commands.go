package fleet

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/bash/pathconv"
	"github.com/qiangli/yoke/pkg/core/assetring"
	"github.com/qiangli/yoke/pkg/core/atlas"
	"gopkg.in/yaml.v3"
)

// A registered command is the sixth fleet noun (`bashy commands add`): a
// command the OPERATOR (or an org, through a shared ring) taught bashy, so
// that it is listed, classified and dispatched exactly like a shipped one.
//
// The record carries exactly ONE implementation — an argv template naming an
// executable the host already has (exec), a pinned release binary bashy
// provisions (download), or an inline body run through bashy itself (script)
// — plus the atlas metadata every shipped command carries: effects, caps,
// group, tier, stage, shape, platforms. The mechanism defaults what it knows
// for certain and refuses to guess the rest; in particular a script body's
// EFFECTS are the author's to declare, because a body can do anything and
// "curated, never inferred" holds for the operator's record too.
//
// Dispatch precedence is builtin → applet → front-door verb → REGISTERED →
// PATH: a registered name may shadow a PATH binary (that is the point) but
// never anything bashy ships — `add` refuses the collision, and a ring entry
// a newer bashy has since claimed is reported as shadowed, never silently
// resolved (see Catalog.CommandShadows).

// Command is one registered command record: `name:` + `kind: command`.
type Command struct {
	RecordLifecycle `yaml:",inline" schema:"-"`
	Name            string `yaml:"name" json:"name" doc:"canonical command name (a bare identifier)"`
	Kind            string `yaml:"kind" json:"kind" doc:"always command"`
	Synopsis        string `yaml:"synopsis,omitempty" json:"synopsis,omitempty" doc:"one line for bashy commands"`
	Long            string `yaml:"long,omitempty" json:"long,omitempty" doc:"help body for bashy commands NAME"`

	// Exactly one of exec / download / script.
	Exec     []string         `yaml:"exec,omitempty" json:"exec,omitempty" doc:"argv template: an absolute path or PATH name plus fixed args; user args are appended, or spliced at a single {args} element"`
	Download *CommandDownload `yaml:"download,omitempty" json:"download,omitempty" doc:"pinned release to provision (binmgr); the sha256 in the record is the trust root"`
	Script   string           `yaml:"script,omitempty" json:"script,omitempty" doc:"inline body run as bashy -c BODY NAME ARGS ($0 = NAME)"`
	Tool     string           `yaml:"tool,omitempty" json:"tool,omitempty" doc:"vendor tool that owns exec: the argv runs through that tool's managed launcher (pinned binary, budget, launch guard, --yes for spend/send/write); exec.0 is the tool's binary name, {args} is the caller's text as one operand, and env, cwd and args are refused"`
	Dialect  string           `yaml:"dialect,omitempty" json:"dialect,omitempty" doc:"script dialect: bashpp (default) or bash"`
	UI       string           `yaml:"ui,omitempty" json:"ui,omitempty" doc:"path to one HTML file relative to this command record, served as an MCP Apps view (text/html;profile=mcp-app)"`

	// The persisted argument schema (command_schema.go). nil = a pre-schema
	// record: untyped pass-through, exactly as before the field existed.
	Args    *CommandSchema `yaml:"args,omitempty" json:"args,omitempty" doc:"argument schema the shell binds and validates before the body runs (typed positionals, flags, enums, defaults); absent = untyped pass-through"`
	Timeout string         `yaml:"timeout,omitempty" json:"timeout,omitempty" doc:"duration bounding an offered invocation; empty uses the runner default"`
	Output  string         `yaml:"output,omitempty" json:"output,omitempty" doc:"when offered: file:<glob> publishes the files the run writes in its workdir as artifacts; empty returns stdout only"`
	Unit    string         `yaml:"unit,omitempty" json:"unit,omitempty" doc:"offer output unit when offered: call (default), seconds or bytes, read from the result's field of that name"`

	// Open capability names and JSON request matchers make a registered
	// command discoverable as a provider without teaching the caller a closed
	// list of provider kinds. Requires uses the same space-time grammar as
	// skills (for example "os=linux,darwin arch=amd64,arm64 has=ffmpeg").
	// Effects and OS remain the command record's existing declarations.
	Provides []string       `yaml:"provides,omitempty" json:"provides,omitempty" doc:"open provider roles implemented by this command (for example transcribe.acquire)"`
	Accepts  []CommandMatch `yaml:"accepts,omitempty" json:"accepts,omitempty" doc:"JSON-pointer/RE2 rules, all of which an automatically selected request must match; empty accepts every request"`
	Requires string         `yaml:"requires,omitempty" json:"requires,omitempty" doc:"skill-compatible applicability expression declaring host, architecture and command dependencies"`
	Route    string         `yaml:"route,omitempty" json:"route,omitempty" doc:"provider route: oss, vendor, browser, or api; empty means oss"`

	// Atlas metadata (closed vocabularies from pkg/atlas).
	Effects []string `yaml:"effects,omitempty" json:"effects,omitempty" doc:"security effects (atlas vocabulary); at least one — script bodies must declare theirs"`
	Caps    []string `yaml:"caps,omitempty" json:"caps,omitempty" doc:"agentic capabilities (atlas vocabulary)"`
	Group   string   `yaml:"group,omitempty" json:"group,omitempty" doc:"functional group (atlas vocabulary); default shellutils"`
	Tier    string   `yaml:"tier,omitempty" json:"tier,omitempty" doc:"execution tier (atlas vocabulary); default userland"`
	Stage   string   `yaml:"stage,omitempty" json:"stage,omitempty" doc:"SDLC stage (atlas vocabulary); default cross"`
	Shape   string   `yaml:"shape,omitempty" json:"shape,omitempty" doc:"output shape: result (default) or verdict"`
	OS      []string `yaml:"os,omitempty" json:"os,omitempty" doc:"supported platforms (darwin linux windows); default all, or the platforms a download carries a digest for"`

	Aliases []string `yaml:"aliases,omitempty" json:"aliases,omitempty" doc:"alternate names (each passes the same collision filter)"`
	Hidden  bool     `yaml:"hidden,omitempty" json:"hidden,omitempty" doc:"omit from default listings (--all shows it)"`
	Env     []string `yaml:"env,omitempty" json:"env,omitempty" doc:"extra KEY=VALUE entries for the child process"`
	Cwd     string   `yaml:"cwd,omitempty" json:"cwd,omitempty" doc:"working directory for the child (absolute); default the caller's"`

	Ring   assetring.Ring   `yaml:"-" json:"ring"`
	source assetring.Source `yaml:"-" json:"-"`
}

// CommandDownload pins a release binary. The record IS the pin: a digest
// for the running platform is required before anything is fetched, and the
// download is verified against it (fail-closed, like every bashy download).
type CommandDownload struct {
	GitHub  string            `yaml:"github,omitempty" json:"github,omitempty" doc:"owner/repo of a GitHub release (one of github/url)"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty" doc:"download URL template with {version} {goos} {goarch} {ext} (one of github/url)"`
	Version string            `yaml:"version,omitempty" json:"version,omitempty" doc:"release tag; required and never latest — there is nothing to pin otherwise"`
	Member  string            `yaml:"member,omitempty" json:"member,omitempty" doc:"executable path inside a .tar.gz/.zip; empty = the download is the raw binary"`
	SHA256  map[string]string `yaml:"sha256,omitempty" json:"sha256,omitempty" doc:"goos/goarch -> hex sha256 of the downloaded artifact; required per platform"`
}

// Dialects a script: body may declare.
const (
	DialectBashPP = "bashpp"
	DialectBash   = "bash"
)

// ArgsToken is the one element of an exec: template that user args replace.
// Without it they are appended.
const ArgsToken = "{args}"

// reservedCommandWords are the words `bashy commands` itself owns: the CRUD
// verbs and the two spellings of the lister. A registered command may not
// take one, whatever the host's catalog says.
var reservedCommandWords = []string{
	"add", "show", "set", "rm", "edit", "schema", "list", "verify", "sync", "command", "commands",
}

// reservedCommandWords returns the words the `commands` verb keeps for itself.
func ReservedCommandWords() []string { return append([]string(nil), reservedCommandWords...) }

var (
	hex64      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	envKeyLine = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	goarches   = []string{"amd64", "arm64", "386", "arm", "riscv64", "ppc64le", "s390x", "loong64", "mips64le"}
)

// ParseCommand reads a command asset and applies the mechanism's defaults
// (never written back). name is the fallback identity when the document
// carries none.
func ParseCommand(name string, body []byte, src assetring.Source) (Command, error) {
	var c Command
	dec := yaml.NewDecoder(strings.NewReader(string(body)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !strings.Contains(err.Error(), "EOF") {
		return Command{}, fmt.Errorf("fleet: command %q: %w", name, err)
	}
	if c.Name == "" {
		c.Name = name
	}
	if src != nil {
		c.Ring = src.Ring()
		if c.UI != "" {
			c.source = src
		}
	}
	c.ApplyDefaults()
	return c, nil
}

// ReadUI reads the view from the source that supplied the winning record.
// An empty declaration has no view.
func (c Command) ReadUI() (string, error) {
	if c.UI == "" {
		return "", nil
	}
	if err := c.validateUI(); err != nil {
		return "", err
	}
	if c.source != nil {
		if html, ok := c.source.File(c.Name, c.UI); ok {
			return string(html), nil
		}
	}
	return "", fmt.Errorf("fleet: command %q: ui %q is missing from the record source; run `bashy commands show %s` and check the relative HTML path", c.Name, c.UI, c.Name)
}

func (c Command) validateUI() error {
	if c.UI != "" && (!fs.ValidPath(c.UI) || c.UI == "." || strings.ContainsAny(c.UI, `\:`)) {
		return fmt.Errorf("fleet: command %q: ui must be a path relative to the record; run `bashy commands set %s --set ui=PATH` with a relative path", c.Name, c.Name)
	}
	return nil
}

func (c *Command) ApplyDefaults() {
	if c.Kind == "" {
		c.Kind = KindCommand
	}
	if c.Group == "" {
		c.Group = atlas.GroupShellutils
	}
	if c.Tier == "" {
		c.Tier = atlas.TierUserland
	}
	if c.Stage == "" {
		c.Stage = atlas.StageCross
	}
	if c.Shape == "" {
		c.Shape = string(atlas.ShapeResult)
	}
	if c.Script != "" && c.Dialect == "" {
		c.Dialect = DialectBashPP
	}
	// A vendor record's effects are the author's to declare, like a script's.
	if len(c.Effects) == 0 && c.Tool == "" {
		switch c.Mode() {
		case atlas.RegisteredExec:
			c.Effects = []string{atlas.EffExec}
		case atlas.RegisteredDownload:
			c.Effects = []string{atlas.EffExec, atlas.EffNet}
		}
	}
	if len(c.OS) == 0 {
		if c.Download != nil && len(c.Download.SHA256) > 0 {
			for k := range c.Download.SHA256 {
				if goos, _, ok := strings.Cut(k, "/"); ok && !slices.Contains(c.OS, goos) {
					c.OS = append(c.OS, goos)
				}
			}
		} else {
			c.OS = atlas.OSes()
		}
	}
	sort.Strings(c.OS)
}

// Mode reports which implementation the record carries: exec, download,
// script, or "" when it carries none (or more than one — Validate says which).
func (c Command) Mode() string {
	n, mode := 0, ""
	if len(c.Exec) > 0 {
		n, mode = n+1, atlas.RegisteredExec
	}
	if c.Download != nil {
		n, mode = n+1, atlas.RegisteredDownload
	}
	if c.Script != "" {
		n, mode = n+1, atlas.RegisteredScript
	}
	if n != 1 {
		return ""
	}
	return mode
}

// names returns the canonical name and every alias.
func (c Command) Names() []string { return EntryNames(c.Name, c.Aliases) }

// AtlasSpec projects the record for atlas.RegisteredEntry.
func (c Command) AtlasSpec() atlas.RegisteredSpec {
	return atlas.RegisteredSpec{
		Kind:    c.Mode(),
		Group:   c.Group,
		Tier:    c.Tier,
		Stage:   c.Stage,
		Shape:   atlas.OutputShape(c.Shape),
		Caps:    c.Caps,
		Effects: c.Effects,
		OS:      c.OS,
	}
}

// Validate checks the record against the closed vocabularies and the
// one-implementation rule. reserved, when non-nil, is the embedding shell's
// answer to "does this name already resolve to something you ship" (see
// WithReservedNames); the ring's own names are checked by the caller.
func (c Command) Validate(reserved ReservedName) error {
	if err := c.validateUI(); err != nil {
		return err
	}
	if c.Output != "" && (!strings.HasPrefix(c.Output, "file:") || strings.TrimPrefix(c.Output, "file:") == "") {
		return fmt.Errorf("fleet: command %q: output must be file:<glob>", c.Name)
	}
	switch c.Unit {
	case "", "call", "seconds", "bytes":
	default:
		return fmt.Errorf("fleet: command %q: unit must be call, seconds or bytes", c.Name)
	}
	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("fleet: command %q: timeout must be a positive duration", c.Name)
		}
	}
	for _, n := range c.Names() {
		if err := ValidName(n); err != nil {
			return err
		}
		if strings.ContainsAny(n, " \t\n") {
			return fmt.Errorf("fleet: command name %q must be a bare identifier", n)
		}
		switch n {
		case "var", "const", "func", "import", "package", "goto":
			return fmt.Errorf("fleet: %q is reserved by Bash++; rename the registered command or alias; to invoke an external program, use command %s, %q, or an explicit path", n, n, n)
		}
		if slices.Contains(reservedCommandWords, n) {
			return fmt.Errorf("fleet: %q is a word `bashy commands` keeps for itself (%s)", n, strings.Join(reservedCommandWords, " "))
		}
		if reserved != nil {
			if holder, taken := reserved(n); taken {
				return fmt.Errorf("fleet: %q already resolves to %s; a registered command may shadow a PATH binary, never a command bashy ships", n, holder)
			}
		}
	}
	if c.Kind != "" && c.Kind != KindCommand {
		return fmt.Errorf("fleet: command %q: kind must be %q, got %q", c.Name, KindCommand, c.Kind)
	}
	if c.Tool != "" {
		if err := c.validateTool(); err != nil {
			return err
		}
	}
	switch c.Mode() {
	case atlas.RegisteredExec:
		if strings.TrimSpace(c.Exec[0]) == "" {
			return fmt.Errorf("fleet: command %q: exec.0 (the executable) is empty", c.Name)
		}
		if n := countToken(c.Exec, ArgsToken); n > 1 {
			return fmt.Errorf("fleet: command %q: exec may carry %s at most once (found %d)", c.Name, ArgsToken, n)
		}
	case atlas.RegisteredDownload:
		if err := c.Download.Validate(c.Name); err != nil {
			return err
		}
	case atlas.RegisteredScript:
		switch c.Dialect {
		case "", DialectBashPP, DialectBash:
		default:
			return fmt.Errorf("fleet: command %q: dialect must be %s or %s, got %q", c.Name, DialectBashPP, DialectBash, c.Dialect)
		}
	default:
		return fmt.Errorf("fleet: command %q: set exactly one of exec, download, script (--set exec.0=… | download.url=… | script=…)", c.Name)
	}
	if len(c.Effects) == 0 {
		return fmt.Errorf("fleet: command %q: effects is empty — a %s body's effects are the author's to declare (--set effects.0=<%s>)",
			c.Name, c.Mode(), strings.Join(atlas.Effects(), "|"))
	}
	if err := inVocab("effects", c.Effects, atlas.Effects()); err != nil {
		return fmt.Errorf("fleet: command %q: %w", c.Name, err)
	}
	if err := inVocab("caps", c.Caps, atlas.Capabilities()); err != nil {
		return fmt.Errorf("fleet: command %q: %w", c.Name, err)
	}
	if err := inVocab("os", c.OS, atlas.OSes()); err != nil {
		return fmt.Errorf("fleet: command %q: %w", c.Name, err)
	}
	if !slices.Contains(atlas.Groups(), c.Group) || c.Group == atlas.GroupShell {
		return fmt.Errorf("fleet: command %q: group %q is not one of %s", c.Name, c.Group, strings.Join(atlas.Groups(), "|"))
	}
	if !slices.Contains(atlas.Tiers(), c.Tier) {
		return fmt.Errorf("fleet: command %q: tier %q is not one of %s", c.Name, c.Tier, strings.Join(atlas.Tiers(), "|"))
	}
	if !slices.Contains(atlas.Stages(), c.Stage) {
		return fmt.Errorf("fleet: command %q: stage %q is not one of %s", c.Name, c.Stage, strings.Join(atlas.Stages(), "|"))
	}
	if c.Shape != string(atlas.ShapeResult) && c.Shape != string(atlas.ShapeVerdict) {
		return fmt.Errorf("fleet: command %q: shape %q is not result|verdict", c.Name, c.Shape)
	}
	for _, kv := range c.Env {
		if !IsEnvAssignment(kv) {
			return fmt.Errorf("fleet: command %q: env entry %q is not KEY=VALUE", c.Name, kv)
		}
	}
	if c.Cwd != "" && !filepath.IsAbs(c.Cwd) {
		return fmt.Errorf("fleet: command %q: cwd %q must be absolute", c.Name, c.Cwd)
	}
	if err := c.Args.Validate(); err != nil {
		return fmt.Errorf("fleet: command %q: %w", c.Name, err)
	}
	if commandApplicability != nil {
		if err := commandApplicability(c); err != nil {
			return fmt.Errorf("fleet: command %q: %w", c.Name, err)
		}
	}
	return nil
}

func (d *CommandDownload) Validate(name string) error {
	if (d.GitHub == "") == (d.URL == "") {
		return fmt.Errorf("fleet: command %q: download needs exactly one of github (owner/repo) or url (template)", name)
	}
	if d.GitHub != "" && strings.Count(d.GitHub, "/") != 1 {
		return fmt.Errorf("fleet: command %q: download.github must be owner/repo, got %q", name, d.GitHub)
	}
	if v := strings.ToLower(strings.TrimSpace(d.Version)); v == "" || v == "latest" {
		return fmt.Errorf("fleet: command %q: download.version is required and never latest — a record is a pin", name)
	}
	if len(d.SHA256) == 0 {
		return fmt.Errorf("fleet: command %q: download.sha256 is empty — a digest per platform is required (--set download.sha256.%s=<hex>); bashy never installs unverified bytes", name, runtime.GOOS+"/"+runtime.GOARCH)
	}
	for k, v := range d.SHA256 {
		goos, goarch, ok := strings.Cut(k, "/")
		if !ok || !slices.Contains(atlas.OSes(), goos) || !IsCommandArch(goarch) {
			return fmt.Errorf("fleet: command %q: download.sha256 key %q is not goos/goarch", name, k)
		}
		if !hex64.MatchString(v) {
			return fmt.Errorf("fleet: command %q: download.sha256.%s is not a 64-hex sha256", name, k)
		}
	}
	return nil
}

func inVocab(field string, vals, vocab []string) error {
	for _, v := range vals {
		if !slices.Contains(vocab, v) {
			return fmt.Errorf("%s value %q is not one of %s", field, v, strings.Join(vocab, "|"))
		}
	}
	return nil
}

func countToken(argv []string, tok string) int {
	n := 0
	for _, a := range argv {
		if a == tok {
			n++
		}
	}
	return n
}

// Argv builds the child argv for one invocation. self is the bashy
// executable (scripts re-enter it); bin is the provisioned binary for a
// download record (see Ensure) and is ignored otherwise.
func (c Command) Argv(self, bin string, args []string) []string {
	if c.Tool != "" {
		return c.toolArgv(self, args)
	}
	switch c.Mode() {
	case atlas.RegisteredExec:
		out := make([]string, 0, len(c.Exec)+len(args))
		spliced := false
		for i, a := range c.Exec {
			// A record that runs bashy itself (`bashy --bashsharp app.bsh`)
			// re-enters the running bashy, as a script record does: a
			// service-started host (the outpost daemon) need not have the
			// install directory on PATH.
			if i == 0 && a == "bashy" && self != "" {
				a = self
			}
			if a == ArgsToken {
				out = append(out, args...)
				spliced = true
				continue
			}
			out = append(out, followRelocated(a))
		}
		if !spliced {
			out = append(out, args...)
		}
		return out
	case atlas.RegisteredDownload:
		return append([]string{bin}, args...)
	case atlas.RegisteredScript:
		out := []string{self}
		if c.Dialect == DialectBash {
			out = append(out, "--no-bashpp")
		}
		out = append(out, "-c", c.Script, c.Name)
		return append(out, args...)
	}
	return nil
}

// Executable reports the program an exec record names and whether the host
// has it (absolute path, or on PATH).
func (c Command) Executable() (string, bool) {
	if c.Mode() != atlas.RegisteredExec {
		return "", false
	}
	if c.Tool != "" {
		// The managed launcher resolves the binary; PATH says nothing about it.
		return "managed tool " + c.Tool, true
	}
	prog := c.Exec[0]
	look := prog
	if runtime.GOOS == "windows" {
		// Presence check only: an MSYS drive path (/c/...) is not absolute to
		// Windows; LookPath on the native form applies PATHEXT. The recorded
		// argv is untouched.
		look = pathconv.NativePath(prog)
	}
	if filepath.IsAbs(look) {
		_, err := exec.LookPath(look)
		return prog, err == nil
	}
	p, err := exec.LookPath(look)
	return p, err == nil
}

// --- catalog ---------------------------------------------------------------

// Commands returns every registered command, name-sorted, across the
// shared and local rings. Entries that fail to parse are reported, never
// hidden.
func (c *Catalog) Commands() ([]Command, []error) {
	var errs []error
	cat := &assetring.Catalog[Command]{
		Sources: c.Sources(dirCommands),
		Parse: func(n string, b []byte, s assetring.Source) Command {
			errs = append(errs, SourceWarnings(s)...)
			r, err := ParseCommand(n, b, s)
			if err != nil {
				errs = append(errs, ParseErr{n, err})
				return Command{Name: n, Kind: KindCommand, Ring: s.Ring()}
			}
			return r
		},
	}
	rows, err := cat.Rows()
	if err != nil {
		return nil, append(errs, err)
	}
	out := make([]Command, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Entry)
	}
	return out, errs
}

// Command resolves a registered command by canonical name or alias.
func (c *Catalog) Command(name string) (Command, bool) {
	cmds, _ := c.Commands()
	for _, r := range cmds {
		if slices.Contains(r.Names(), name) {
			return r, true
		}
	}
	return Command{}, false
}

// CommandDirs returns every directory the commands ring is read from, in
// precedence order (shared dirs, then the local store). A hot-path caller
// fingerprints these to know when to reload.
func (c *Catalog) CommandDirs() []string {
	dirs := append([]string(nil), c.sharedDirs(dirCommands)...)
	if !c.cfg.noLocal {
		dirs = append(dirs, c.NounDir(dirCommands))
	}
	return dirs
}

// CommandShadows reports the ring entries the embedding shell now ships a
// command for (see WithReservedNames): each is skipped at dispatch and named
// here so the operator can rename it. Without a reserved-name predicate it
// reports nothing, because it cannot know.
func (c *Catalog) CommandShadows() map[string]string {
	out := map[string]string{}
	if c.cfg.reservedName == nil {
		return out
	}
	cmds, _ := c.Commands()
	for _, r := range cmds {
		for _, n := range r.Names() {
			if holder, taken := c.cfg.reservedName(n); taken {
				out[r.Name] = holder
				break
			}
		}
	}
	return out
}

// --- writes ----------------------------------------------------------------

// checkCommand is every rule a command write answers to: the closed
// vocabularies, the one-implementation rule, and the embedding shell's
// reserved names (a registered command may shadow PATH, never a shipped one).
func (c *Catalog) checkCommand(r Command) error {
	if err := r.Validate(c.cfg.reservedName); err != nil {
		return err
	}
	return c.checkCommandTool(r)
}

// SaveCommand validates and writes a command into the local store as
// canonical YAML.
func (c *Catalog) SaveCommand(r Command) error {
	r.ApplyDefaults()
	if err := c.checkCommand(r); err != nil {
		return err
	}
	r.Kind = KindCommand
	data, err := Marshal(r)
	if err != nil {
		return err
	}
	return WriteEntry(c.NounDir(dirCommands), r.Name, data)
}

// MaterializeCommand copies a command into the local store if needed and
// returns the path an editor should open.
func (c *Catalog) MaterializeCommand(name string) (string, error) {
	r, ok := c.Command(name)
	if !ok {
		return "", fmt.Errorf("fleet: no registered command %q", name)
	}
	if r.Ring != RingLocal() {
		if err := c.SaveCommand(r); err != nil {
			return "", err
		}
	}
	return EntryPath(c.NounDir(dirCommands), r.Name)
}

// RemoveCommand deletes a command from the local store.
func (c *Catalog) RemoveCommand(name string) error {
	return RemoveEntry(c.NounDir(dirCommands), dirCommands, name)
}

// VerifyCommand checks that a registered command is usable on this host:
// the record validates, its name is not shadowed by something bashy now
// ships, an exec program is present, a download record carries a digest for
// this platform and provisions (network on a cache miss — this is the one
// verb that fetches on purpose), and a script body passes the wired probe.
func (c *Catalog) VerifyCommand(ctx context.Context, name string) Check {
	chk := Check{Kind: KindCommand, Name: name}
	r, ok := c.Command(name)
	if !ok {
		chk.Reason = "not in the ring"
		return chk
	}
	chk.Name = r.Name
	if err := r.Validate(nil); err != nil {
		chk.Reason = err.Error()
		return chk
	}
	if holder, taken := c.shadowedBy(r); taken {
		chk.Reason = "shadowed: " + holder + " now owns this name; rename the record (commands set " + r.Name + " --set name=…)"
		return chk
	}
	if r.Tool != "" {
		if err := c.checkCommandTool(r); err != nil {
			chk.Reason = err.Error()
			return chk
		}
		if t, _ := c.Tool(r.Tool); !t.Active() {
			chk.Reason = "vendor tool " + r.Tool + " is not usable on this host; run `bashy tool verify " + r.Tool + "`"
			return chk
		}
		chk.OK, chk.Reason, chk.Detail = true, "vendor tool", r.Tool
		return chk
	}
	switch r.Mode() {
	case atlas.RegisteredExec:
		p, present := r.Executable()
		if !present {
			chk.Reason = "not installed: " + r.Exec[0] + " is not on PATH"
			return chk
		}
		chk.OK, chk.Reason, chk.Detail = true, "exec", p
	case atlas.RegisteredDownload:
		p, err := c.installCommand(ctx, r)
		if err != nil {
			chk.Reason = err.Error()
			return chk
		}
		chk.OK, chk.Reason, chk.Detail = true, "download (provisioned)", p
	case atlas.RegisteredScript:
		if c.cfg.commandProbe == nil {
			chk.OK, chk.Reason, chk.Warn = true, "script", "no syntax probe wired in this build; the body was not parsed"
			return chk
		}
		reason, ok := c.cfg.commandProbe(r)
		if !ok {
			chk.Reason = "script: " + reason
			return chk
		}
		chk.OK, chk.Reason = true, "script"
	}
	return chk
}

func (c *Catalog) shadowedBy(r Command) (string, bool) {
	if c.cfg.reservedName == nil {
		return "", false
	}
	for _, n := range r.Names() {
		if holder, taken := c.cfg.reservedName(n); taken {
			return holder, true
		}
	}
	return "", false
}

// CommandSchema is the argument surface of one registered command.
type CommandSchema struct {
	Positionals []CommandParameter `yaml:"positionals,omitempty" json:"positionals,omitempty" doc:"positional arguments in order; required ones first, then optional (a default makes one optional)"`
	Flags       []CommandFlag      `yaml:"flags,omitempty" json:"flags,omitempty" doc:"named arguments (--name, --name=value; -x for a shorthand); a bool flag given without a value is true"`
}

// CommandParameter is one positional argument.
type CommandParameter struct {
	Name     string   `yaml:"name" json:"name" doc:"parameter name (a bare identifier; what an error message calls it)"`
	Type     string   `yaml:"type,omitempty" json:"type,omitempty" doc:"string (default) | int | float | bool; the value is converted before the body runs"`
	Required bool     `yaml:"required,omitempty" json:"required,omitempty" doc:"the invocation must supply it (a required positional may not carry a default)"`
	Default  string   `yaml:"default,omitempty" json:"default,omitempty" doc:"value bound when the invocation omits it; must convert to type and, with an enum, be one of its entries"`
	Enum     []string `yaml:"enum,omitempty" json:"enum,omitempty" doc:"the closed set of accepted values (non-empty entries, each in the canonical spelling of type)"`
}

// CommandFlag is one named argument. Name is used as --name and Shorthand,
// when set, as -x.
type CommandFlag struct {
	Name      string   `yaml:"name" json:"name" doc:"long flag name, used as --name (letters, digits, _ and -; no leading dash)"`
	Shorthand string   `yaml:"shorthand,omitempty" json:"shorthand,omitempty" doc:"short spelling, used as -x (letters and digits)"`
	Type      string   `yaml:"type,omitempty" json:"type,omitempty" doc:"string (default) | int | float | bool; a bool flag given with no value binds to true"`
	Required  bool     `yaml:"required,omitempty" json:"required,omitempty" doc:"the invocation must supply it (a required flag may not carry a default)"`
	Default   string   `yaml:"default,omitempty" json:"default,omitempty" doc:"value bound when the invocation omits it; must convert to type and, with an enum, be one of its entries"`
	Enum      []string `yaml:"enum,omitempty" json:"enum,omitempty" doc:"the closed set of accepted values (non-empty entries, each in the canonical spelling of type)"`
}

// CommandSchemaTypes returns the types a positional or flag may declare.
func CommandSchemaTypes() []string {
	return []string{ArgTypeString, ArgTypeInt, ArgTypeFloat, ArgTypeBool}
}

// IsEmpty reports whether the schema declares nothing (or is nil). An empty
// but present schema is meaningful — the command accepts no arguments — so
// callers must not collapse it to nil.
func (s *CommandSchema) IsEmpty() bool {
	return s == nil || len(s.Positionals) == 0 && len(s.Flags) == 0
}

// Validate refuses a schema the binder could not honor, naming the `--set`
// path of the offending field (args.positionals.<i>.…, args.flags.<i>.…).
// A nil schema is valid: it is the pre-schema record. The rules are a
// superset of the binder's own structural checks, so a record this accepts
// is one the shell accepts; anything looser here would save a record that
// fails at every invocation.
func (s *CommandSchema) Validate() error {
	if s == nil {
		return nil
	}
	seen := make(map[string]bool, len(s.Positionals))
	optionalSeen := false
	for i, p := range s.Positionals {
		at := fmt.Sprintf("args.positionals.%d", i)
		if p.Name == "" {
			return fmt.Errorf("%s: name is empty", at)
		}
		if !argParamName.MatchString(p.Name) {
			return fmt.Errorf("%s: name %q is not a bare identifier", at, p.Name)
		}
		if seen[p.Name] {
			return fmt.Errorf("%s: duplicate positional %q", at, p.Name)
		}
		seen[p.Name] = true
		if p.Required && optionalSeen {
			return fmt.Errorf("%s: required positional %q follows an optional one — required positionals come first", at, p.Name)
		}
		if err := validateArgLiterals(at, p.Type, p.Required, p.Default, p.Enum); err != nil {
			return err
		}
		if !p.Required {
			optionalSeen = true
		}
	}
	seenLong := make(map[string]bool, len(s.Flags))
	seenShort := make(map[string]bool, len(s.Flags))
	for i, f := range s.Flags {
		at := fmt.Sprintf("args.flags.%d", i)
		if f.Name == "" {
			return fmt.Errorf("%s: name is empty", at)
		}
		if !argFlagName.MatchString(f.Name) {
			return fmt.Errorf("%s: name %q is not a flag name (letters, digits, _ and -; no leading dash — the record names the flag, the invocation spells --%s)", at, f.Name, strings.TrimLeft(f.Name, "-"))
		}
		if seenLong[f.Name] {
			return fmt.Errorf("%s: duplicate flag %q", at, f.Name)
		}
		seenLong[f.Name] = true
		if f.Shorthand != "" {
			if !argShorthand.MatchString(f.Shorthand) {
				return fmt.Errorf("%s: shorthand %q is not letters and digits (no leading dash)", at, f.Shorthand)
			}
			if seenShort[f.Shorthand] {
				return fmt.Errorf("%s: duplicate shorthand %q", at, f.Shorthand)
			}
			seenShort[f.Shorthand] = true
		}
		if err := validateArgLiterals(at, f.Type, f.Required, f.Default, f.Enum); err != nil {
			return err
		}
	}
	return nil
}

// validateArgLiterals checks the parts a positional and a flag share: the
// type, the required/default exclusion, the enum, and that the default is
// a value the binder would accept.
func validateArgLiterals(at, typ string, required bool, def string, enum []string) error {
	if !slices.Contains(CommandSchemaTypes(), argType(typ)) {
		return fmt.Errorf("%s.type: %q is not one of %s", at, typ, strings.Join(CommandSchemaTypes(), "|"))
	}
	for j, e := range enum {
		if e == "" {
			return fmt.Errorf("%s.enum.%d: an enum entry may not be empty", at, j)
		}
		canon, err := CanonicalArgValue(typ, e)
		if err != nil {
			return fmt.Errorf("%s.enum.%d: %w", at, j, err)
		}
		if canon != e {
			return fmt.Errorf("%s.enum.%d: %q is not the canonical %s spelling (%q) the binder compares against", at, j, e, argType(typ), canon)
		}
		if slices.Contains(enum[:j], e) {
			return fmt.Errorf("%s.enum.%d: duplicate entry %q", at, j, e)
		}
	}
	if required && def != "" {
		return fmt.Errorf("%s: required and default are exclusive — a required argument is never defaulted", at)
	}
	if def != "" {
		canon, err := CanonicalArgValue(typ, def)
		if err != nil {
			return fmt.Errorf("%s.default: %w", at, err)
		}
		if len(enum) > 0 && !slices.Contains(enum, canon) {
			return fmt.Errorf("%s.default: %q is not one of %s", at, def, strings.Join(enum, "|"))
		}
	}
	return nil
}

func argType(typ string) string {
	if typ == "" {
		return ArgTypeString
	}
	return typ
}

// CanonicalArgValue converts one schema literal to the spelling the binder
// produces for a value of typ, or reports why it cannot. Same rules as the
// binder's conversion: base-10 int, Go float syntax, strconv bool spellings.
func CanonicalArgValue(typ, value string) (string, error) {
	switch argType(typ) {
	case ArgTypeString:
		return value, nil
	case ArgTypeInt:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return "", fmt.Errorf("%q is not an int", value)
		}
		return strconv.FormatInt(n, 10), nil
	case ArgTypeFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return "", fmt.Errorf("%q is not a float", value)
		}
		return strconv.FormatFloat(f, 'g', -1, 64), nil
	case ArgTypeBool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return "", fmt.Errorf("%q is not a bool", value)
		}
		return strconv.FormatBool(b), nil
	}
	return "", fmt.Errorf("type %q is not one of %s", typ, strings.Join(CommandSchemaTypes(), "|"))
}

// CommandInstaller provisions a pinned download record for the current host.
type CommandInstaller interface {
	InstallCommand(context.Context, Command) (string, error)
}

type InstallCommandFunc func(context.Context, Command) (string, error)

func (f InstallCommandFunc) InstallCommand(ctx context.Context, command Command) (string, error) {
	return f(ctx, command)
}

func (c *Catalog) installCommand(ctx context.Context, rec Command) (string, error) {
	if installer := c.cfg.hooks.Installer; installer != nil {
		return installer.InstallCommand(ctx, rec)
	}
	return "", fmt.Errorf("fleet: command %q: download installer is unavailable", rec.Name)
}

var (
	argParamName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	argFlagName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	argShorthand = regexp.MustCompile(`^[A-Za-z0-9]+$`)
)

// The closed type vocabulary of a schema value. The empty string means
// string, so a record that names no type reads as untyped.
const (
	ArgTypeString = "string"
	ArgTypeInt    = "int"
	ArgTypeFloat  = "float"
	ArgTypeBool   = "bool"
)

// RegisterCommandApplicability installs optional provider validation at init.
func RegisterCommandApplicability(check func(Command) error) { commandApplicability = check }

var commandApplicability func(Command) error

func IsEnvAssignment(s string) bool { return envKeyLine.MatchString(s) }
func IsCommandArch(s string) bool   { return slices.Contains(goarches, s) }
