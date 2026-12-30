package fleet

// A newer catalog without a new bashy: `fleet update COMMIT`, `--undo` and
// `fleet status`.
//
// The download is one complete commit of github.com/dhnt/fleet. It stands in
// for the built-in tools, models, agents and plans; it is never mixed with
// them, because half of one version and half of another is a catalog nobody
// checked. Shared folders, the organisation's catalog and local changes apply
// on top of it exactly as they do on the built-in one.
//
//	$BASHY_HOME/fleet/catalog/active.json       which version is used
//	$BASHY_HOME/fleet/catalog/versions/VERSION  the files of one version
//
// The choice is a file and not a variable, so a background service reads the
// same catalog as the terminal.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/coreutils/pkg/schedule"
	"github.com/qiangli/yoke/pkg/gomod"
	"github.com/qiangli/yoke/pkg/src/home"
)

const (
	// CatalogModule is where the shipped catalog is published.
	CatalogModule = "github.com/dhnt/fleet"

	// CatalogSchema is the newest catalog format this code reads. The catalog
	// names its own in the file SCHEMA; no file means 1. Raise both when an
	// older bashy would start a tool wrongly by not knowing a new field.
	//
	// 2: a tool that chooses its model inside the ACP session
	// (acp_session_model). Without it the tool answers with its own default.
	CatalogSchema = 2

	catalogSchemaFile  = "SCHEMA"
	catalogActiveFile  = "active.json"
	catalogReleaseFile = "release.json"
)

// newestCommitHint names main only: a plain ls-remote also lists pull requests.
const newestCommitHint = "the newest commit on main: bashy git ls-remote https://" + CatalogModule + " refs/heads/main"

// catalogNouns are the folders the catalog module holds.
var catalogNouns = []string{dirTools, dirModels, dirAgents, dirPlans}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{12,40}$`)

// CatalogRelease identifies one version of the catalog.
type CatalogRelease struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	Sum       string `json:"sum,omitempty"`
	Installed string `json:"installed,omitempty"`
}

type catalogChoice struct {
	extra    map[string]json.RawMessage
	Active   string `json:"active"`
	Previous string `json:"previous,omitempty"`
}

// catalogDownloads is the folder that holds downloaded catalogs. The two function
// fields are the outside world; tests replace them.
type catalogDownloads struct {
	dir     string
	builtin func() string
	run     gomod.Runner
}

func defaultDownloads() catalogDownloads {
	return catalogDownloads{dir: catalogDir(), builtin: builtinCatalogVersion}
}

// catalogDir follows $BASHY_FLEET_DIR like the local store does, so a process
// that was given its own fleet folder never reads the person's download.
func catalogDir() string {
	if d := os.Getenv("BASHY_FLEET_DIR"); d != "" {
		return filepath.Join(d, "catalog")
	}
	return filepath.Join(home.Home(), "fleet", "catalog")
}

// builtinCatalogVersion is the catalog version this program was built with,
// or "" when it was built from a local folder and has none. Tests replace it.
var builtinCatalogVersion = func() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, d := range bi.Deps {
		if d.Path != CatalogModule {
			continue
		}
		if d.Replace != nil {
			d = d.Replace
		}
		if d.Path == CatalogModule && semver.IsValid(d.Version) {
			return d.Version
		}
	}
	return ""
}

func (s catalogDownloads) versionDir(v string) string { return filepath.Join(s.dir, "versions", v) }

func (s catalogDownloads) choice() (catalogChoice, error) {
	var c catalogChoice
	b, err := os.ReadFile(filepath.Join(s.dir, catalogActiveFile))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &c)
		if err == nil {
			err = json.Unmarshal(b, &c.extra)
			delete(c.extra, "active")
			delete(c.extra, "previous")
		}
	}
	for _, v := range []string{c.Active, c.Previous} {
		if err == nil && v != "" && !semver.IsValid(v) {
			err = fmt.Errorf("%q is not a version", v)
		}
	}
	if err != nil {
		return catalogChoice{}, fmt.Errorf("the record of the downloaded catalog is unreadable (%w); go back to the built-in one with: bashy fleet update --undo", err)
	}
	return c, nil
}

// use reports the folder of the download to read, or why there is none.
func (s catalogDownloads) use(c catalogChoice) (dir, reason string) {
	if c.Active == "" {
		return "", "no catalog was downloaded"
	}
	builtin := s.builtin()
	switch {
	case builtin == "":
		return "", "this bashy was built from a local catalog folder, which is used instead of the download"
	case semver.Compare(c.Active, builtin) < 0:
		return "", "the downloaded catalog is older than the built-in one"
	case semver.Compare(c.Active, builtin) == 0:
		return "", "the downloaded catalog is the same as the built-in one"
	}
	dir = s.versionDir(c.Active)
	for _, noun := range catalogNouns {
		if st, err := os.Stat(filepath.Join(dir, baselineRoot, noun)); err != nil || !st.IsDir() {
			return "", "files of the downloaded catalog are missing; go back with: bashy fleet update --undo"
		}
	}
	return dir, "the downloaded catalog is newer than the built-in one"
}

// downloadedBaseline returns the active download for a noun it holds. An
// explicit other root, a test's baseline, or a noun of this package has none.
func (c *Catalog) downloadedBaseline(noun string) (fs.FS, bool) {
	if c.cfg.baseFS != nil || !slices.Contains(catalogNouns, noun) || c.cfg.root != DefaultRoot() {
		return nil, false
	}
	s := defaultDownloads()
	choice, err := s.choice()
	if err != nil {
		return nil, false
	}
	dir, _ := s.use(choice)
	if dir == "" {
		return nil, false
	}
	return os.DirFS(dir), true
}

// CatalogStatus is what `fleet status` reports.
type CatalogStatus struct {
	Used       string          `json:"used"` // built-in | downloaded
	Reason     string          `json:"reason"`
	Builtin    string          `json:"builtin,omitempty"`
	Downloaded *CatalogRelease `json:"downloaded,omitempty"`
	Previous   string          `json:"previous,omitempty"`
	Seeds      string          `json:"seeds,omitempty"`
	Auto       CatalogAuto     `json:"auto"`
	AutoNote   string          `json:"auto_note,omitempty"`
}

func (s catalogDownloads) status() CatalogStatus {
	st := CatalogStatus{Used: "built-in", Builtin: s.builtin()}
	if seedsOff() {
		st.Seeds = SeedsEnv + "=" + os.Getenv(SeedsEnv) + " switches shipped entries off, built-in and downloaded alike"
	}
	var err error
	if st.Auto, err = s.auto(); err != nil {
		st.AutoNote = err.Error()
	} else if st.Auto.On && !schedule.EngineState().Running {
		st.AutoNote = "the scheduler is not running, so no check happens; start it with: bashy service enable schedule"
	}
	c, err := s.choice()
	if err != nil {
		st.Reason = err.Error()
		return st
	}
	dir, reason := s.use(c)
	st.Reason, st.Previous = reason, c.Previous
	if dir != "" {
		st.Used = "downloaded"
	}
	if c.Active != "" {
		r := s.release(c.Active)
		st.Downloaded = &r
	}
	return st
}

func (s catalogDownloads) release(v string) CatalogRelease {
	r := CatalogRelease{}
	if b, err := os.ReadFile(filepath.Join(s.versionDir(v), catalogReleaseFile)); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	r.Version = v
	return r
}

// CatalogChange lists what an update or undo did to one folder. A changed
// tool can start a different command, so the names are always reported.
type CatalogChange struct {
	Noun    string   `json:"noun"`
	Added   []string `json:"added,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// CatalogUpdate is the result of an update or undo.
type CatalogUpdate struct {
	CatalogStatus
	Note    string          `json:"note,omitempty"`
	Changes []CatalogChange `json:"changes,omitempty"`
}

func (s catalogDownloads) lock(intent string) (*lockfile.Lock, error) {
	if err := os.MkdirAll(filepath.Join(s.dir, "versions"), 0o755); err != nil {
		return nil, notSwitched(err)
	}
	l, err := lockfile.AcquireWithin(filepath.Join(s.dir, "update.lock"), 10*time.Second,
		lockfile.Holder{Name: "fleet " + intent, PID: os.Getpid(), Intent: intent, Since: time.Now()})
	if errors.Is(err, lockfile.ErrHeld) {
		return nil, fmt.Errorf("another catalog update is running (%w); nothing was changed. See the result with: bashy fleet status", err)
	}
	if err != nil {
		return nil, notSwitched(err)
	}
	return l, nil
}

// update downloads one commit, checks it and makes it active. Any failure
// leaves the catalog in use as it was.
func (s catalogDownloads) update(ctx context.Context, commit string) (CatalogUpdate, error) {
	var none CatalogUpdate
	if !commitPattern.MatchString(commit) {
		return none, fmt.Errorf("%q is not an exact commit; nothing was changed. A branch or tag can move, and a tool entry holds commands. Name 12 to 40 hexadecimal digits: bashy fleet update COMMIT (%s)", commit, newestCommitHint)
	}
	builtin := s.builtin()
	if builtin == "" {
		return none, errors.New("this bashy was built from a local catalog folder, so a download would not be used; nothing was changed. Install a published bashy with: bashy self update")
	}
	return s.install(ctx, commit, nil)
}

// install downloads a commit or a released version, checks it and makes it
// active. allowed is asked under the lock, right before the switch.
func (s catalogDownloads) install(ctx context.Context, version string, allowed func() error) (CatalogUpdate, error) {
	var none CatalogUpdate
	builtin := s.builtin()
	released := semver.IsValid(version)
	info, err := gomod.ModuleDir(ctx, CatalogModule+"@"+version, false, s.run)
	if err != nil && released {
		return none, fmt.Errorf("release %s could not be downloaded and verified; nothing was changed: %w", version, err)
	}
	if err != nil {
		return none, fmt.Errorf("commit %s could not be downloaded and verified; nothing was changed: %w. Use a commit on main (%s)", version, err, newestCommitHint)
	}
	commit := version
	if released {
		if commit = ""; info.Origin != nil {
			commit = info.Origin.Hash
		}
		if info.Version != version {
			return none, fmt.Errorf("release %s resolved to %s; nothing was changed", version, info.Version)
		}
	} else if !sameCommit(info, commit) {
		return none, fmt.Errorf("commit %s resolved to %s, which is another commit; nothing was changed. A branch or tag may have that name; use all 40 digits of the commit", commit, info.Version)
	}
	if info.Sum == "" {
		return none, fmt.Errorf("the download of %s has no checksum; nothing was changed. Try again with: bashy fleet update %s", info.Version, commit)
	}
	switch semver.Compare(info.Version, builtin) {
	case -1:
		return none, fmt.Errorf("%s is older than the built-in catalog %s and would hide its newer entries; nothing was changed. To leave a downloaded catalog use: bashy fleet update --undo", info.Version, builtin)
	case 0:
		return none, fmt.Errorf("%s is the built-in catalog; nothing was changed. To leave a downloaded catalog use: bashy fleet update --undo", info.Version)
	}

	l, err := s.lock("update")
	if err != nil {
		return none, err
	}
	defer l.Release()
	if allowed != nil {
		if err := allowed(); err != nil {
			return none, fmt.Errorf("nothing was changed: %w", err)
		}
	}

	var before map[string]map[string]string
	err = s.switchVersion(info.Version, func(old catalogChoice, stage string) (bool, error) {
		before = s.files(old)
		rel := CatalogRelease{Version: info.Version, Commit: commit, Sum: info.Sum, Installed: time.Now().UTC().Format(time.RFC3339)}
		if err := stageCatalog(info.Dir, stage, rel); err != nil {
			return false, fmt.Errorf("catalog %s was refused; nothing was changed: %w", info.Version, err)
		}

		if old.Active == info.Version {
			if dir, _ := s.use(old); dir != "" {
				return false, nil
			}
		}

		return true, nil
	})
	if err != nil {
		return none, err
	}
	return CatalogUpdate{CatalogStatus: s.status(), Changes: compareCatalogs(before, s.files(catalogChoice{Active: info.Version}))}, nil
}

// With the update lock held, switchVersion is shared by catalog and pack installs. Only a complete,
// verified staging tree can reach the atomic choice write.
func (s catalogDownloads) switchVersion(version string, stageFiles func(catalogChoice, string) (bool, error)) error {
	old, err := s.choice()
	if err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	stage, err := os.MkdirTemp(s.dir, "new-")
	if err != nil {
		return notSwitched(err)
	}
	defer os.RemoveAll(stage)
	if old.extra == nil {
		old.extra = make(map[string]json.RawMessage)
	}
	use, err := stageFiles(old, stage)
	if err != nil || !use {
		return err
	}
	// A folder of this version that is still here is left over or damaged.
	dst := s.versionDir(version)
	if err := os.RemoveAll(dst); err != nil {
		return notSwitched(err)
	}
	if err := os.Rename(stage, dst); err != nil {
		return notSwitched(err)
	}
	next := catalogChoice{Active: version, Previous: old.Active, extra: old.extra}
	if old.Active == version {
		next.Previous = old.Previous
	}
	if err := s.activate(next); err != nil {
		return notSwitched(err)
	}
	s.prune(next)
	return nil
}

// undo returns to the catalog that was active before, then to the built-in one.
func (s catalogDownloads) undo() (CatalogUpdate, error) {
	var none CatalogUpdate
	l, err := s.lock("undo")
	if err != nil {
		return none, err
	}
	defer l.Release()
	old, err := s.choice()
	if err == nil && old.Active == "" {
		if a, err := s.auto(); err == nil && a.On {
			if err := s.switchAuto(false); err != nil {
				return none, err
			}
			return CatalogUpdate{CatalogStatus: s.status(), Note: "no downloaded catalog is active; " + autoOffNote}, nil
		}
		return none, errors.New("no downloaded catalog is active, so there is nothing to undo; see: bashy fleet status")
	}
	before := s.files(old)
	next := old.undoChoice()
	note := ""
	if next.Active != "" {
		if dir, reason := s.use(next); dir == "" {
			reason, _, _ = strings.Cut(reason, ";")
			note = fmt.Sprintf("the catalog before it, %s, was skipped: %s", next.Active, reason)
			next.Active = ""
		}
	}
	// Off first, or the next run would bring the bad version back.
	if a, err := s.auto(); err != nil || a.On {
		if err := s.switchAuto(false); err != nil {
			return none, err
		}
		if note != "" {
			note += ". "
		}
		note += autoOffNote
	}
	if err := s.activate(next); err != nil {
		return none, notSwitched(err)
	}
	return CatalogUpdate{CatalogStatus: s.status(), Note: note, Changes: compareCatalogs(before, s.files(next))}, nil
}

// notSwitched explains a failure between the checks and the switch.
func notSwitched(err error) error {
	return fmt.Errorf("the catalog in use was not changed: %w. Free the disk or fix the folder permissions, then try again; see: bashy fleet status", err)
}

func (c catalogChoice) undoChoice() catalogChoice {
	return catalogChoice{Active: c.Previous, extra: c.extra}
}

// activate switches in one step and retains fields from newer writers.
func (s catalogDownloads) activate(c catalogChoice) error {
	if len(c.extra) == 0 {
		return s.writeRecord(catalogActiveFile, c)
	}
	fields := map[string]any{"active": c.Active}
	if c.Previous != "" {
		fields["previous"] = c.Previous
	}
	for k, v := range c.extra {
		fields[k] = v
	}
	return s.writeRecord(catalogActiveFile, fields)
}

func (s catalogDownloads) writeRecord(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, "record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.dir, name))
}

// prune drops versions that neither the active choice nor an undo needs.
func (s catalogDownloads) prune(keep catalogChoice) {
	entries, _ := os.ReadDir(filepath.Join(s.dir, "versions"))
	for _, e := range entries {
		if v := e.Name(); v != keep.Active && v != keep.Previous {
			_ = os.RemoveAll(s.versionDir(v))
		}
	}
}

func sameCommit(info gomod.Info, commit string) bool {
	if info.Origin != nil && info.Origin.Hash != "" {
		return strings.HasPrefix(info.Origin.Hash, commit)
	}
	rev, err := module.PseudoVersionRev(info.Version)
	return err == nil && strings.HasPrefix(commit, rev)
}

// stageCatalog copies the entries of src into stage and checks the result.
func stageCatalog(src, stage string, rel CatalogRelease) error {
	if err := checkCatalogSchema(src); err != nil {
		return err
	}
	for _, noun := range catalogNouns {
		entries, err := os.ReadDir(filepath.Join(src, noun))
		if err != nil {
			return fmt.Errorf("its folder %s cannot be read: %w", noun, err)
		}
		dst := filepath.Join(stage, baselineRoot, noun)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return err
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || filepath.Ext(e.Name()) != ext {
				continue
			}
			b, err := os.ReadFile(filepath.Join(src, noun, e.Name()))
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
				return err
			}
		}
	}
	if err := checkCatalog(os.DirFS(stage)); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rel, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, catalogReleaseFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Chmod(stage, 0o755)
}

func checkCatalogSchema(src string) error {
	b, err := os.ReadFile(filepath.Join(src, catalogSchemaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 1 {
		return fmt.Errorf("its %s file does not hold a number; choose another commit", catalogSchemaFile)
	}
	if n > CatalogSchema {
		return fmt.Errorf("it has catalog format %d and this bashy reads up to %d; get a newer bashy first with: bashy self update", n, CatalogSchema)
	}
	return nil
}

// checkCatalog refuses a catalog with an entry that cannot be read, a name
// claimed twice, an agent without its tool or model, or a first-party tool
// missing. It looks at the download alone, whatever this computer adds.
func checkCatalog(fsys fs.FS) error {
	c := New(WithBaselineFS(fsys), WithoutLocalStore(), WithoutCloudOverlay(), func(c *Config) { c.alone = true })
	tools, errs := c.Tools(true)
	models, e := c.Models()
	errs = append(errs, e...)
	agents, e := c.Agents()
	errs = append(errs, e...)
	plans, e := c.Plans()
	errs = append(errs, e...)
	for noun, n := range map[string]int{dirTools: len(tools), dirModels: len(models), dirAgents: len(agents), dirPlans: len(plans)} {
		if n == 0 {
			errs = append(errs, fmt.Errorf("it holds no %s", noun))
		}
	}
	for _, a := range c.CheckAliases() {
		errs = append(errs, a)
	}
	for _, a := range agents {
		if _, _, _, err := c.Binding(a.Name); err != nil {
			errs = append(errs, err)
		}
	}
	shipped, _ := New(WithBaselineFS(baselineFS), WithoutLocalStore(), WithoutCloudOverlay(), func(c *Config) { c.alone = true }).Tools(true)
	for _, t := range shipped {
		if t.Builtin && !slices.ContainsFunc(tools, func(n Tool) bool { return n.Name == t.Name && n.Builtin }) {
			errs = append(errs, fmt.Errorf("the first-party tool %s is missing", t.Name))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w. Choose another commit", errors.Join(errs...))
	}
	return nil
}

// files reads the four folders that a choice makes active.
func (s catalogDownloads) files(c catalogChoice) map[string]map[string]string {
	var src fs.FS = baselineFS
	if dir, _ := s.use(c); dir != "" {
		src = os.DirFS(dir)
	}
	out := map[string]map[string]string{}
	for _, noun := range catalogNouns {
		out[noun] = map[string]string{}
		names, _ := fs.Glob(src, baselineRoot+"/"+noun+"/*"+ext)
		for _, n := range names {
			b, _ := fs.ReadFile(src, n)
			out[noun][strings.TrimSuffix(filepath.Base(n), ext)] = string(b)
		}
	}
	return out
}

func compareCatalogs(before, after map[string]map[string]string) []CatalogChange {
	var out []CatalogChange
	for _, noun := range catalogNouns {
		ch := CatalogChange{Noun: noun}
		for n, body := range after[noun] {
			if old, ok := before[noun][n]; !ok {
				ch.Added = append(ch.Added, n)
			} else if old != body {
				ch.Changed = append(ch.Changed, n)
			}
		}
		for n := range before[noun] {
			if _, ok := after[noun][n]; !ok {
				ch.Removed = append(ch.Removed, n)
			}
		}
		if len(ch.Added)+len(ch.Changed)+len(ch.Removed) > 0 {
			slices.Sort(ch.Added)
			slices.Sort(ch.Changed)
			slices.Sort(ch.Removed)
			out = append(out, ch)
		}
	}
	return out
}

// NewCatalogCmds returns the `update` and `status` commands of `fleet`.
func NewCatalogCmds() []*cobra.Command {
	var undo, updateJSON, statusJSON bool
	var auto, released string
	update := &cobra.Command{
		Use:   "update COMMIT | --undo | --auto on|off",
		Short: "Take a newer catalog of tools, models, agents and plans without a new bashy",
		Long: `update downloads one exact commit of ` + CatalogModule + `, checks it and makes
it active, for the terminal and for background services. If any check fails,
nothing changes. It prints the entries that were added, changed or removed: a
tool entry holds the command that starts the tool, so read them like code.

The download is verified with Go's public checksum record. Your own Go
settings (GOPRIVATE, GONOSUMDB, GOSUMDB) can switch that lookup off.

Automatic update is off unless you switch it on. It takes released versions
only, never the newest commit, and posts each change on the message board.
--undo switches it off again.

Local changes, shared folders and the organisation's catalog still apply on
top. A bashy that ships a newer catalog than the download uses its own.

  bashy fleet update 9d7c528b1234
  bashy fleet update --undo     return to the catalog used before
  bashy fleet update --auto on  take each new release by itself, once a day
  bashy fleet status            show which catalog is used, and why`,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			asked := len(args)
			for _, on := range []bool{undo, released != "", cmd.Flags().Changed("auto")} {
				if on {
					asked++
				}
			}
			if asked != 1 {
				return errors.New("name one commit, --undo or --auto: bashy fleet update COMMIT, bashy fleet update --undo, or bashy fleet update --auto on")
			}
			s := defaultDownloads()
			var res CatalogUpdate
			var err error
			switch {
			case undo:
				res, err = s.undo()
			case released != "":
				s.dir = released
				res, err = s.updateReleased(cmd.Context(), postCatalogNews(cmd.Context()))
			case len(args) == 1:
				res, err = s.update(cmd.Context(), args[0])
			case auto != "on" && auto != "off":
				err = fmt.Errorf("--auto %q is not known; use: bashy fleet update --auto on, or bashy fleet update --auto off", auto)
			default:
				if err = s.setAuto(auto == "on"); err == nil {
					if updateJSON {
						return printCatalogJSON(cmd, s.status())
					}
					printCatalogStatus(cmd, s.status())
					return nil
				}
			}
			if err != nil {
				return err
			}
			if updateJSON {
				return printCatalogJSON(cmd, res)
			}
			printCatalogStatus(cmd, res.CatalogStatus)
			if res.Note != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "note:       %s\n", res.Note)
			}
			if len(res.Changes) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no entry changed")
			}
			for _, ch := range res.Changes {
				for _, part := range []struct {
					word  string
					names []string
				}{{"added", ch.Added}, {"changed", ch.Changed}, {"removed", ch.Removed}} {
					if len(part.names) > 0 {
						fmt.Fprintf(cmd.OutOrStdout(), "%s %s: %s\n", ch.Noun, part.word, strings.Join(part.names, ", "))
					}
				}
			}
			return nil
		},
	}
	update.Flags().BoolVar(&undo, "undo", false, "return to the catalog used before, or to the built-in one")
	update.Flags().StringVar(&auto, "auto", "", "on: take each new release by itself; off: only when asked (default)")
	update.Flags().StringVar(&released, "released", "", "what the daily job runs: take the newest release into this catalog folder if automatic update is on")
	_ = update.Flags().MarkHidden("released")
	update.Flags().BoolVar(&updateJSON, "json", false, "print the result as JSON")
	status := &cobra.Command{
		Use:          "status",
		Short:        "Show the built-in and the downloaded catalog and which one is used",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st := defaultDownloads().status()
			if statusJSON {
				return printCatalogJSON(cmd, st)
			}
			printCatalogStatus(cmd, st)
			return nil
		},
	}
	status.Flags().BoolVar(&statusJSON, "json", false, "print the status as JSON")
	return []*cobra.Command{update, status}
}

func printCatalogJSON(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printCatalogStatus(cmd *cobra.Command, st CatalogStatus) {
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "used:       %s (%s)\n", st.Used, st.Reason)
	builtin := st.Builtin
	if builtin == "" {
		builtin = "no version (local folder)"
	}
	fmt.Fprintf(w, "built-in:   %s\n", builtin)
	if d := st.Downloaded; d != nil {
		fmt.Fprintf(w, "downloaded: %s, installed %s\n", d.Version, d.Installed)
	}
	if st.Previous != "" {
		fmt.Fprintf(w, "undo to:    %s\n", st.Previous)
	}
	word := "off"
	if st.Auto.On {
		word = "on, once a day"
	}
	if st.Auto.LastCheck != "" {
		word += fmt.Sprintf("; last check %s: %s", st.Auto.LastCheck, st.Auto.Result)
	}
	fmt.Fprintf(w, "automatic:  %s\n", word)
	if st.AutoNote != "" {
		fmt.Fprintf(w, "note:       %s\n", st.AutoNote)
	}
	if st.Seeds != "" {
		fmt.Fprintf(w, "note:       %s\n", st.Seeds)
	}
}
