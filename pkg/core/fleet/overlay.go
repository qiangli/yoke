package fleet

import (
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/qiangli/yoke/pkg/core/assetring"
	"gopkg.in/yaml.v3"
)

// Only documents carrying overlay: true are merged. Older local documents
// remain full replacements until an operator reviews their migration.
type overlaySource struct {
	assetring.Source
	lower []assetring.Source
	noun  string
}

// Fingerprint forwards to the wrapped local source. The lower rings an
// overlay merges into are listed as Sources of their own, so the catalog's
// combined fingerprint already covers them.
func (s overlaySource) Fingerprint() (string, bool) {
	if f, ok := s.Source.(assetring.Fingerprinter); ok {
		return f.Fingerprint()
	}
	return "", false
}

func (s overlaySource) Body(name string) ([]byte, bool) {
	body, ok := s.Source.Body(name)
	if !ok || !IsOverlay(body) {
		return body, ok
	}
	for i := len(s.lower) - 1; i >= 0; i-- {
		if base, found := s.lower[i].Body(name); found {
			merged, err := MergeOverlay(base, body, s.noun)
			if err != nil {
				return []byte("[invalid fleet overlay: " + err.Error() + "]"), true
			}
			return merged, true
		}
	}
	return []byte("[fleet overlay has no lower entry]"), true
}

// Warnings forwards deferred warnings from a wrapped source (the .bsh
// renderer) so the catalog parse path still sees them through the
// overlay.
func (s overlaySource) Warnings() []error {
	if w, ok := s.Source.(interface{ Warnings() []error }); ok {
		return w.Warnings()
	}
	return nil
}

func IsOverlay(body []byte) bool {
	var head struct {
		Overlay bool `yaml:"overlay"`
	}
	return yaml.Unmarshal(body, &head) == nil && head.Overlay
}

type YamlMap = map[string]any

func DecodeMap(body []byte) (YamlMap, error) {
	var m YamlMap
	if err := yaml.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("expected YAML mapping")
	}
	return m, nil
}

func mergeMap(base, patch YamlMap) YamlMap {
	for k, v := range patch {
		if k == "overlay" {
			continue
		}
		if child, ok := v.(YamlMap); ok {
			if old, ok := base[k].(YamlMap); ok {
				base[k] = mergeMap(old, child)
			} else {
				base[k] = child
			}
		} else {
			base[k] = v
		}
	}
	return base
}

func MergeOverlay(lower, overlay []byte, noun string) ([]byte, error) {
	base, err := DecodeMap(lower)
	if err != nil {
		return nil, err
	}
	patch, err := DecodeMap(overlay)
	if err != nil {
		return nil, err
	}
	if noun == dirAgents {
		// Agent files may contain several identities. Overlay just the named
		// identity while leaving its siblings in the lower file intact.
		bs, bok := base["agents"].([]any)
		ps, pok := patch["agents"].([]any)
		if !pok || len(ps) == 0 {
			return nil, fmt.Errorf("agent overlay needs named agents and a lower agent file")
		}
		if !bok {
			p, ok := ps[0].(YamlMap)
			if !ok {
				return nil, fmt.Errorf("agent overlay item is not a mapping")
			}
			name, _ := p["name"].(string)
			if _, present := base["name"]; !present {
				base["name"] = name
				if id, _ := p["id"].(string); id != "" {
					base["name"] = id
				}
			}
			bs = []any{base}
			base = YamlMap{"agents": bs}
		}
		for _, item := range ps {
			p, ok := item.(YamlMap)
			if !ok {
				return nil, fmt.Errorf("agent overlay item is not a mapping")
			}
			name, _ := p["name"].(string)
			found := false
			for i, current := range bs {
				b, ok := current.(YamlMap)
				if !ok {
					continue
				}
				// A lower ring may already have renamed this member. Only
				// fall back to the name for records predating stable ids.
				baseID, _ := b["id"].(string)
				if baseID == "" {
					baseID, _ = b["name"].(string)
				}
				patchID, _ := p["id"].(string)
				if patchID != "" && patchID == baseID || patchID == "" && (name == baseID || b["name"] == name) {
					bs[i] = mergeMap(b, p)
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("agent %q is missing from lower file", name)
			}
		}
		delete(patch, "agents")
	}
	return yaml.Marshal(mergeMap(base, patch))
}

// diffMap records changed leaves. A missing field in the updated canonical
// struct is an explicit null, including zero, false, empty string and nil.
func diffMap(before, after YamlMap) YamlMap {
	out := YamlMap{}
	for k, old := range before {
		newValue, ok := after[k]
		if !ok {
			out[k] = nil
			continue
		}
		if a, ok := old.(YamlMap); ok {
			if b, ok := newValue.(YamlMap); ok {
				if d := diffMap(a, b); len(d) != 0 {
					out[k] = d
				}
				continue
			}
		}
		if !reflect.DeepEqual(old, newValue) {
			out[k] = newValue
		}
	}
	for k, v := range after {
		if _, ok := before[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func setOverlayPath(patch, after YamlMap, path string) {
	parts := strings.Split(path, ".")
	// A list is a single YAML field. Replacing that field is explicit and
	// keeps index/name edits deterministic without inventing list tombstones.
	p, a := patch, after
	for i, key := range parts {
		value, exists := a[key]
		if i == len(parts)-1 || !exists {
			if exists {
				p[key] = value
			} else {
				p[key] = nil
			}
			return
		}
		child, ok := value.(YamlMap)
		if !ok {
			p[key] = value
			return
		}
		a = child
		next, ok := p[key].(YamlMap)
		if !ok {
			next = YamlMap{}
			p[key] = next
		}
		p = next
	}
}

func (c *Catalog) LowerEntry(noun, name string) (string, []byte, bool) {
	Sources := c.Sources(noun)
	for i := len(Sources) - 1; i >= 0; i-- {
		if Sources[i].Ring() == RingLocal() {
			continue
		}
		if noun == dirAgents {
			Names, err := Sources[i].Names()
			if err != nil {
				continue
			}
			for _, file := range Names {
				b, ok := Sources[i].Body(file)
				if !ok {
					continue
				}
				parsed, err := ParseAgentFile(file, b, nil)
				if err != nil {
					continue
				}
				for _, a := range parsed.Agents {
					if a.ID == name || a.Name == name {
						return file, b, true
					}
				}
			}
		} else if b, ok := Sources[i].Body(name); ok {
			return name, b, true
		}
	}
	return "", nil, false
}

func (c *Catalog) lowerBody(noun, name string) ([]byte, bool) {
	_, body, ok := c.LowerEntry(noun, name)
	return body, ok
}

func (c *Catalog) SaveChanged(noun, name string, before, after any, paths []string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	switch v := after.(type) {
	case Model:
		if v.Band < 0 || v.Band > MaxBand {
			return fmt.Errorf("fleet: band %d is out of range (1-%d, or 0 for unpegged)", v.Band, MaxBand)
		}
	case Agent:
		old, ok := before.(Agent)
		if !ok || old.ID != v.ID {
			return fmt.Errorf("fleet: member id is fixed")
		}
		if v.ID != "" {
			name = v.ID
		}
		if err := ValidEffort(v.Effort); err != nil {
			return err
		}
	}
	fileName, lower, found := c.LowerEntry(noun, name)
	if !found {
		if record := c.record(noun); record != nil {
			return record.saveValue(c, after)
		}
	}
	path, err := EntryPath(c.NounDir(noun), fileName)
	if err != nil {
		return err
	}
	var existing YamlMap
	if body, err := os.ReadFile(path); err == nil {
		if !IsOverlay(body) {
			return fmt.Errorf("fleet: %s %q is a full-copy local override; run %s migrate %s before setting it", noun, name, strings.TrimSuffix(noun, "s"), name)
		}
		existing, err = DecodeMap(body)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if existing == nil {
		existing = YamlMap{"overlay": true}
	}
	if noun == dirAgents {
		before = AgentFile{Agents: []Agent{before.(Agent)}}
		after = AgentFile{Agents: []Agent{after.(Agent)}}
	}
	oldBytes, err := Marshal(before)
	if err != nil {
		return err
	}
	newBytes, err := Marshal(after)
	if err != nil {
		return err
	}
	oldMap, err := DecodeMap(oldBytes)
	if err != nil {
		return err
	}
	newMap, err := DecodeMap(newBytes)
	if err != nil {
		return err
	}
	if noun == dirAgents {
		oldAgent := oldMap["agents"].([]any)[0].(YamlMap)
		newAgent := newMap["agents"].([]any)[0].(YamlMap)
		patch := diffMap(oldAgent, newAgent)
		for _, p := range paths {
			setOverlayPath(patch, newAgent, p)
		}
		patch["name"] = after.(AgentFile).Agents[0].Name
		if patch["name"] != name || oldAgent["name"] != name {
			patch["id"] = name
		}
		if agents, ok := existing["agents"].([]any); ok {
			found := false
			for i, item := range agents {
				m, ok := item.(YamlMap)
				if ok && (m["name"] == name || m["id"] == name) {
					agents[i] = mergeMap(m, patch)
					found = true
					break
				}
			}
			if !found {
				agents = append(agents, patch)
			}
			existing["agents"] = agents
		} else {
			existing["agents"] = []any{patch}
		}
	} else {
		patch := diffMap(oldMap, newMap)
		for _, p := range paths {
			setOverlayPath(patch, newMap, p)
		}
		patch["name"] = name
		mergeMap(existing, patch)
	}
	data, err := yaml.Marshal(existing)
	if err != nil {
		return err
	}
	// Validate the merged document against the typed parser before writing.
	merged, err := MergeOverlay(lower, data, noun)
	if err != nil {
		return err
	}
	if record := c.record(noun); record != nil {
		recs, err := record.parse(name, merged)
		if err != nil {
			return err
		}
		if record.check != nil {
			for _, rec := range recs {
				if err := record.check(c, rec); err != nil {
					return err
				}
			}
		}
	}
	return WriteEntry(c.NounDir(noun), fileName, data)
}

func (c *Catalog) record(noun string) *RecordSpec {
	if record := c.cfg.hooks.Record; record != nil {
		return record(noun)
	}
	return coreRecords[noun]
}

// Initialize after the catalog methods referenced by these specs are defined.
var coreRecords map[string]*RecordSpec

func init() {
	coreRecords = map[string]*RecordSpec{
		dirTools:    ToolRecord(),
		dirModels:   ModelRecord(ParseModel, nil),
		dirAgents:   AgentRecord(nil, nil, nil),
		dirCommands: CommandRecord(),
	}
}
