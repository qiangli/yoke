package fleet

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/core/assetring"
	"gopkg.in/yaml.v3"
)

// Writes always land in the host-local ring. An entry that comes from the
// embedded baseline, a shared dir, or an org overlay becomes a sparse local
// overlay on first modification. Lower Sources are never mutated.

// ringLocal is the only writable ring.
func RingLocal() assetring.Ring { return assetring.RingLocal }

// MaterializeTool creates an empty local overlay if needed and returns its path.
func (c *Catalog) MaterializeTool(name string) (string, error) {
	t, ok := c.Tool(name)
	if !ok {
		return "", fmt.Errorf("fleet: no tool %q", name)
	}
	if err := c.requireMigrated(dirTools, t.Name); err != nil {
		return "", err
	}
	if t.Ring != RingLocal() {
		if err := c.SaveChanged(dirTools, t.Name, t, t, nil); err != nil {
			return "", err
		}
	}
	return EntryPath(c.NounDir(dirTools), t.Name)
}

// MaterializeModel creates an empty local overlay if needed.
func (c *Catalog) MaterializeModel(name string) (string, error) {
	m, ok := c.Model(name)
	if !ok {
		return "", fmt.Errorf("fleet: no model %q", name)
	}
	if err := c.requireMigrated(dirModels, m.Name); err != nil {
		return "", err
	}
	if m.Ring != RingLocal() {
		if err := c.SaveChanged(dirModels, m.Name, m, m, nil); err != nil {
			return "", err
		}
	}
	return EntryPath(c.NounDir(dirModels), m.Name)
}

// MaterializeAgent creates an empty local overlay if needed.
func (c *Catalog) MaterializeAgent(name string) (string, error) {
	a, ok := c.Agent(name)
	if !ok {
		return "", fmt.Errorf("fleet: no agent %q", name)
	}
	if err := c.requireMigrated(dirAgents, a.Name); err != nil {
		return "", err
	}
	if a.Ring != RingLocal() {
		if err := c.SaveChanged(dirAgents, a.Name, a, a, nil); err != nil {
			return "", err
		}
	}
	fileName := a.ID
	if lowerFile, _, ok := c.LowerEntry(dirAgents, a.ID); ok {
		fileName = lowerFile
	}
	return EntryPath(c.NounDir(dirAgents), fileName)
}

func (c *Catalog) requireMigrated(noun, name string) error {
	fileName, _, ok := c.LowerEntry(noun, name)
	if !ok {
		return nil
	}
	path, err := EntryPath(c.NounDir(noun), fileName)
	if err != nil {
		return err
	}
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !IsOverlay(body) {
		return fmt.Errorf("fleet: %s %q is a full-copy local override; run %s migrate %s before editing it", noun, name, strings.TrimSuffix(noun, "s"), name)
	}
	return nil
}

// SaveTool writes a sparse overlay when a lower tool exists, else a full entry.
func (c *Catalog) SaveTool(t Tool) error {
	if err := ValidName(t.Name); err != nil {
		return err
	}
	if t.Kind == "" {
		t.Kind = ToolKindCLI
	}
	if body, ok := c.lowerBody(dirTools, t.Name); ok {
		base, err := ParseTool(t.Name, body, nil)
		if err != nil {
			return err
		}
		// Host adoption supplies only the host executable and its installation
		// record. The sealed-image recipe belongs to the declared tool and must
		// survive that narrower update.
		if t.CLI.Linux.Install == "" && len(t.CLI.Linux.Requires) == 0 && t.CLI.Linux.Binary == "" {
			t.CLI.Linux = base.CLI.Linux
		}
		return c.SaveChanged(dirTools, t.Name, base, t, nil)
	}
	data, err := Marshal(t)
	if err != nil {
		return err
	}
	return WriteEntry(c.NounDir(dirTools), t.Name, data)
}

// SaveModel writes a sparse overlay when a lower model exists, else a full entry.
func (c *Catalog) SaveModel(m Model) error {
	if err := ValidName(m.Name); err != nil {
		return err
	}
	if m.Band < 0 || m.Band > MaxBand {
		return fmt.Errorf("fleet: band %d is out of range (1-%d, or 0 for unpegged)", m.Band, MaxBand)
	}
	if body, ok := c.lowerBody(dirModels, m.Name); ok {
		base, err := c.parseModel(m.Name, body, nil)
		if err != nil {
			return err
		}
		return c.SaveChanged(dirModels, m.Name, base, m, nil)
	}
	data, err := Marshal(m)
	if err != nil {
		return err
	}
	return WriteEntry(c.NounDir(dirModels), m.Name, data)
}

// SaveAgent writes a sparse overlay when a lower agent exists, else a full
// agent file envelope.
func (c *Catalog) SaveAgent(a Agent) error {
	// Alias lookup can be ambiguous. Never interpret that as permission
	// to overwrite a historical mailbox or its record on disk.
	rows, _ := c.AgentEntries()
	for _, other := range rows {
		if other.Name == a.Name && (a.ID == "" || a.ID == other.ID) {
			continue
		}
		for _, reserved := range append([]string{other.ID, other.Name}, other.Previous...) {
			if strings.EqualFold(a.Name, reserved) {
				return fmt.Errorf("fleet: name %q is reserved by %q", a.Name, other.Name)
			}
		}
	}
	if current, ok := c.Agent(a.Name); ok && (current.Name == a.Name || current.ID == a.Name || slices.Contains(current.Previous, a.Name)) {
		if current.Name != a.Name || a.ID != "" && current.ID != a.ID || !slices.Equal(current.Previous, a.Previous) {
			return fmt.Errorf("fleet: member id and name history are fixed; use agent rename %s NEW-NAME", current.Name)
		}
		a.ID = current.ID
	} else if a.ID != "" && a.ID != a.Name || len(a.Previous) > 0 {
		return fmt.Errorf("fleet: cannot assign another member's id or name history")
	}
	return c.saveAgent(a)
}

func (c *Catalog) saveAgent(a Agent) error {
	if err := ValidName(a.Name); err != nil {
		return err
	}
	if err := ValidEffort(a.Effort); err != nil {
		return err
	}
	if a.Permission == "" {
		a.Permission = PermissionAuto
	}
	if !ValidPermission(a.Permission) {
		return fmt.Errorf("fleet: agent %q has invalid permission %q (want auto, ask, review, or deny)", a.Name, a.Permission)
	}
	if validate := c.cfg.hooks.ValidateAgent; validate != nil {
		if err := validate(a); err != nil {
			return err
		}
	}
	// Store the binding by canonical name, whatever the caller typed. `agents
	// add x --model opus` is a fine thing to write and a terrible thing to
	// persist: `opus` floats, so the saved identity would change meaning under
	// the file. A half that does not resolve is left alone — binding ahead of
	// installing is legitimate, and refusing it here would be a new failure
	// mode for no gain.
	if m, ok := c.Model(a.Model); ok {
		a.Model = m.Name
	}
	if t, ok := c.Tool(a.Tool); ok {
		a.Tool = t.Name
	}
	if a.ID == "" {
		a.ID = a.Name
	}
	if err := ValidName(a.ID); err != nil {
		return err
	}
	if body, ok := c.lowerBody(dirAgents, a.ID); ok {
		file, err := ParseAgentFile(a.ID, body, nil)
		if err != nil {
			return err
		}
		for _, base := range file.Agents {
			if base.ID == a.ID {
				return c.SaveChanged(dirAgents, a.ID, base, a, nil)
			}
		}
		return fmt.Errorf("fleet: lower agent file %q has no matching identity", a.Name)
	}
	data, err := Marshal(AgentFile{Agents: []Agent{a}})
	if err != nil {
		return err
	}
	return WriteEntry(c.NounDir(dirAgents), a.ID, data)
}

// RemoveTool deletes a tool from the local store.
func (c *Catalog) RemoveTool(name string) error {
	return RemoveEntry(c.NounDir(dirTools), dirTools, name)
}

// RemoveModel deletes a model from the local store.
func (c *Catalog) RemoveModel(name string) error {
	return RemoveEntry(c.NounDir(dirModels), dirModels, name)
}

// RemoveAgent deletes an agent from the local store.
func (c *Catalog) RemoveAgent(name string) error {
	if a, ok := c.Agent(name); ok && a.Name == name {
		name = a.ID
	}
	if fileName, _, ok := c.LowerEntry(dirAgents, name); ok {
		path, err := EntryPath(c.NounDir(dirAgents), fileName)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) && fileName != name {
				return RemoveEntry(c.NounDir(dirAgents), dirAgents, name)
			}
			return fmt.Errorf("fleet: agent %q is not in the local store: %w", name, err)
		}
		if !IsOverlay(body) {
			if fileName != name {
				return fmt.Errorf("fleet: full-copy agent file %q contains multiple identities; migrate it before removing one", fileName)
			}
			return RemoveEntry(c.NounDir(dirAgents), dirAgents, fileName)
		}
		patch, err := DecodeMap(body)
		if err != nil {
			return err
		}
		items, ok := patch["agents"].([]any)
		if !ok {
			return fmt.Errorf("fleet: agent overlay %q has no agents", fileName)
		}
		for i, item := range items {
			m, ok := item.(YamlMap)
			if ok && (m["name"] == name || m["id"] == name) {
				items = append(items[:i], items[i+1:]...)
				if len(items) == 0 {
					return os.Remove(path)
				}
				patch["agents"] = items
				data, err := yaml.Marshal(patch)
				if err != nil {
					return err
				}
				return WriteEntry(c.NounDir(dirAgents), fileName, data)
			}
		}
		return fmt.Errorf("fleet: agent %q has no local override", name)
	}
	return RemoveEntry(c.NounDir(dirAgents), dirAgents, name)
}

// ClaimName reports an error when name (or any of its aliases) already
// belongs to a different entry of this kind. Aliasing one entry many times
// is free; one name meaning two things is not.
func (c *Catalog) ClaimName(kind, canonical string, aliases []string, force bool) error {
	if force {
		return nil
	}

	for _, n := range EntryNames(canonical, aliases) {
		if holder, ok := c.lookup(kind, n); ok && holder != canonical {
			return fmt.Errorf("fleet: %s name %q already belongs to %q (use --force to take it)", kind, n, holder)
		}
	}
	return nil
}

// readSource loads an asset document from a path, or from r when the path
// is "-".
func readSource(path string, r io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(r)
	}
	return os.ReadFile(path)
}

// looksLikePath distinguishes `agents add ./codex.yaml` from
// `agents add 007 --tool codex`. A bare identifier is a name.
func LooksLikePath(s string) bool {
	return s == "-" || strings.ContainsAny(s, `/\`) || strings.HasSuffix(s, ext) ||
		strings.HasSuffix(s, ".yml")
}

// mergeAliases applies --add-alias / --rm-alias to an alias list.
func MergeAliases(cur, add, rm []string) []string {
	drop := map[string]bool{}
	for _, a := range rm {
		drop[a] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(cur)+len(add))
	for _, a := range append(append([]string{}, cur...), add...) {
		if a == "" || drop[a] || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

// ValidEffort accepts an empty (undeclared) effort or one lowercase word such
// as low, medium, high, xhigh or max. Which words a tool accepts is the tool's
// business — the CLI rejects an unknown level itself — but a value that could
// smuggle a second flag or config key into an argv never reaches one.
func ValidEffort(e string) error {
	if e == "" {
		return nil
	}
	for _, r := range e {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return fmt.Errorf("fleet: effort %q must be one lowercase word (e.g. low, medium, high)", e)
		}
	}
	return nil
}

// validName rejects anything that would escape the store or collide with
// the extension. Entry names are identifiers, not paths.
func ValidName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("fleet: empty name")
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("fleet: name %q must not contain a path separator", name)
	case strings.HasPrefix(name, "."):
		return fmt.Errorf("fleet: name %q must not start with a dot", name)
	case strings.Contains(name, ".."):
		return fmt.Errorf("fleet: name %q must not contain %q", name, "..")
	}
	return nil
}

// entryPath is where a named entry lives, given its already-resolved
// directory. Reads and writes share this resolution so they can never
// disagree about where the local store is.
func EntryPath(dir, name string) (string, error) {
	if err := ValidName(name); err != nil {
		return "", err
	}
	return filepath.Join(dir, name+ext), nil
}

// writeEntry saves an entry's canonical bytes atomically. A temp file in
// the destination directory is renamed over the target, so a concurrent
// reader never observes a half-written asset.
func WriteEntry(dir, name string, data []byte) error {
	path, err := EntryPath(dir, name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once the rename succeeds
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return RenameOver(tmpName, path)
}

// renameOver replaces dst with src. Windows can fail a rename onto an
// existing file that another process still has open; retry briefly.
func RenameOver(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	for i := 0; i < 5; i++ {
		time.Sleep(20 * time.Millisecond)
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
	}
	return err
}

// removeEntry deletes an entry from the local store. Removing an entry
// that only exists in a lower ring is an error, not a silent no-op: the
// caller asked to delete something the local store does not own.
func RemoveEntry(dir, noun, name string) error {
	path, err := EntryPath(dir, name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("fleet: %s %q is not in the local store (it may come from a lower ring)", noun, name)
	}
	return os.Remove(path)
}

func baseName(path string) string {
	if path == "-" {
		return ""
	}
	s := path
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	for _, e := range []string{ext, ".yml"} {
		s = strings.TrimSuffix(s, e)
	}
	return s
}

func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *Catalog) lookup(kind, name string) (string, bool) {
	if lookup := c.cfg.hooks.Lookup; lookup != nil {
		return lookup(kind, name)
	}
	switch kind {
	case KindTool:
		rec, ok := c.Tool(name)
		return rec.Name, ok
	case KindModel:
		rec, ok := c.Model(name)
		return rec.Name, ok
	case KindAgent:
		rec, ok := c.Agent(name)
		return rec.Name, ok
	case KindCommand:
		rec, ok := c.Command(name)
		return rec.Name, ok
	}
	return "", false
}
