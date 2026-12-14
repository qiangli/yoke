package team

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"gopkg.in/yaml.v3"
)

//go:embed templates/*.yaml
var shippedFS embed.FS

// Template is YAML data: a reusable set of roles.
type Template struct {
	Name  string         `yaml:"name" json:"name"`
	Roles []TemplateRole `yaml:"roles" json:"roles"`
}

// TemplateRole is one role in a template; Name is the base name without scope suffix.
type TemplateRole struct {
	Name   string `yaml:"name" json:"name"`
	Budget *int32 `yaml:"budget,omitempty" json:"budget,omitempty"`
	// Decides lists the need kinds the seat answers; empty means info and decision.
	Decides []string `yaml:"decides,omitempty" json:"decides,omitempty"`
}

// TemplateInfo lists a template and where it came from.
type TemplateInfo struct {
	Name   string         `json:"name"`
	Source string         `json:"source"` // shipped|saved
	Roles  []TemplateRole `json:"roles"`
}

func templatesDir() (string, error) {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(home, ".bashy")
	}
	return filepath.Join(home, "team", "templates"), nil
}

func parseTemplate(data []byte) (Template, error) {
	var t Template
	if err := yaml.Unmarshal(data, &t); err != nil {
		return t, err
	}
	t.Name = normalizeLabel(t.Name)
	if t.Name == "" || len(t.Roles) == 0 {
		return t, fmt.Errorf("template needs a name and at least one role")
	}
	for _, r := range t.Roles {
		if normalizeLabel(r.Name) == "" {
			return t, fmt.Errorf("template role with empty name")
		}
		if r.Budget != nil && *r.Budget < 0 {
			return t, fmt.Errorf("template role %q has negative budget", r.Name)
		}
	}
	return t, nil
}

func shippedTemplates() ([]TemplateInfo, error) {
	entries, err := shippedFS.ReadDir("templates")
	if err != nil {
		return nil, err
	}
	var out []TemplateInfo
	for _, e := range entries {
		data, err := shippedFS.ReadFile("templates/" + e.Name())
		if err != nil {
			return nil, err
		}
		t, err := parseTemplate(data)
		if err != nil {
			return nil, err
		}
		out = append(out, TemplateInfo{Name: t.Name, Source: "shipped", Roles: t.Roles})
	}
	slices.SortFunc(out, func(a, b TemplateInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func loadTemplate(name string) (Template, string, error) {
	name = normalizeLabel(name)
	// Saved wins over shipped (same rule as kb pages).
	dir, err := templatesDir()
	if err == nil {
		if data, err := os.ReadFile(filepath.Join(dir, name+".yaml")); err == nil {
			t, err := parseTemplate(data)
			return t, "saved", err
		}
	}
	for _, info := range mustShipped() {
		if info.Name == name {
			return Template{Name: info.Name, Roles: info.Roles}, "shipped", nil
		}
	}
	return Template{}, "", refuse("bashy team templates", "template %q does not exist", name)
}

func mustShipped() []TemplateInfo {
	out, _ := shippedTemplates()
	return out
}

// ListTemplates returns shipped plus saved templates (saved shadows shipped).
func ListTemplates() ([]TemplateInfo, error) {
	out, err := shippedTemplates()
	if err != nil {
		return nil, err
	}
	byName := map[string]int{}
	for i, t := range out {
		byName[t.Name] = i
	}
	dir, err := templatesDir()
	if err != nil {
		return out, nil
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		t, err := parseTemplate(data)
		if err != nil {
			continue
		}
		info := TemplateInfo{Name: t.Name, Source: "saved", Roles: t.Roles}
		if i, ok := byName[t.Name]; ok {
			out[i] = info
		} else {
			byName[t.Name] = len(out)
			out = append(out, info)
		}
	}
	slices.SortFunc(out, func(a, b TemplateInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func scopeSuffix(scope string) string {
	if n, ok := strings.CutPrefix(scope, "sprint:"); ok {
		return n
	}
	if id, ok := strings.CutPrefix(scope, "task:"); ok {
		return id
	}
	return "host"
}

func parentForScope(g graph, scope string) (string, error) {
	if n, ok := strings.CutPrefix(scope, "sprint:"); ok {
		label := "conductor:" + n
		if _, exists := g[label]; !exists {
			return "", refuse("bashy team show --scope "+scope, "conductor seat %q does not exist", label)
		}
		return label, nil
	}
	return "steward", nil
}

func templateLabel(base, scope string) string {
	base = normalizeLabel(base)
	// Strip an existing scope suffix so save->apply round-trips.
	if i := strings.LastIndex(base, ":"); i >= 0 {
		base = base[:i]
	}
	return base + ":" + scopeSuffix(scope)
}

// ApplyTemplate grafts every template role under the scope's conductor (or steward).
func ApplyTemplate(actor caller, tmpl Template, scope string) ([]Role, error) {
	scope = normalizeLabel(scope)
	if !validScope(scope) {
		return nil, refuse("bashy team apply "+tmpl.Name+" --scope sprint:1", "invalid scope %q (expected host, sprint:N, task:ID or app:NAME)", scope)
	}
	path, err := storePath()
	if err != nil {
		return nil, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "apply team template"})
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	fixed, err := spine(now, r)
	if err != nil {
		return nil, err
	}
	g := fixed.withCustom(r, now)
	parent, err := parentForScope(g, scope)
	if err != nil {
		return nil, err
	}
	applyCmd := "bashy team apply " + tmpl.Name + " --scope " + scope
	if !g.mayManage(actor, parent) {
		return nil, refuse(askSteward(applyCmd), "%q cannot apply template %q to %q, which is outside its reporting subtree", actor.name, tmpl.Name, scope)
	}
	var created []Role
	for _, tr := range tmpl.Roles {
		label := templateLabel(tr.Name, scope)
		if !validLabel(label) || reserved(label) {
			return nil, refuse("bashy team templates", "template role %q yields invalid label %q", tr.Name, label)
		}
		if _, exists := g[label]; exists {
			return nil, refuse("bashy team show --scope "+scope, "role %q already exists", label)
		}
		kinds := []string{"info", "decision"}
		if len(tr.Decides) > 0 {
			kinds = parseList(strings.Join(tr.Decides, ","))
		}
		role := Role{Label: label, ReportsTo: parent, Scope: scope, Decides: &Decisions{Kinds: kinds}}
		if tr.Budget != nil {
			b := *tr.Budget
			role.Budget = &b
		}
		r.Roles[label] = role
		created = append(created, role)
	}
	change := mutation{verb: "apply", actor: actor}
	if len(created) > 0 {
		change.role = created[0]
	}
	if err := fixed.withCustom(r, now).validate(r, change); err != nil {
		return nil, err
	}
	if err := save(path, r); err != nil {
		return nil, err
	}
	return created, nil
}

// SaveTemplate snapshots the custom roles in scope as a reusable template.
func SaveTemplate(name, scope string) (Template, error) {
	name = normalizeLabel(name)
	scope = normalizeLabel(scope)
	if name == "" || !validLabel(name) {
		return Template{}, refuse("bashy team templates", "invalid template name %q", name)
	}
	if !validScope(scope) {
		return Template{}, refuse("bashy team save "+name+" --scope sprint:1", "invalid scope %q (expected host, sprint:N, task:ID or app:NAME)", scope)
	}
	g, err := loadGraph(time.Now())
	if err != nil {
		return Template{}, err
	}
	suffix := ":" + scopeSuffix(scope)
	var roles []TemplateRole
	for _, label := range sortedLabels(g) {
		entry := g[label]
		if entry.Scope != scope || reserved(label) {
			continue
		}
		base := strings.TrimSuffix(label, suffix)
		tr := TemplateRole{Name: base}
		if entry.Budget != nil {
			b := *entry.Budget
			tr.Budget = &b
		}
		if entry.Decides != nil && !slices.Equal(entry.Decides.Kinds, []string{"info", "decision"}) {
			tr.Decides = entry.Decides.Kinds
		}
		roles = append(roles, tr)
	}
	if len(roles) == 0 {
		return Template{}, refuse("bashy team show --scope "+scope, "no custom roles in scope %q to save", scope)
	}
	tmpl := Template{Name: name, Roles: roles}
	data, err := yaml.Marshal(tmpl)
	if err != nil {
		return Template{}, err
	}
	dir, err := templatesDir()
	if err != nil {
		return Template{}, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Template{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, name+".yaml"), data, 0o600); err != nil {
		return Template{}, err
	}
	return tmpl, nil
}
