package fleet

import (
	"fmt"

	"github.com/qiangli/yoke/pkg/assetring"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"gopkg.in/yaml.v3"
)

// Canonical asset keys are `name:` and `kind:`. Tool assets authored
// before that was settled spell them `kit:` and `type:`. Both are read;
// only the canonical pair is written.
//
// This is the Day-1 half of a two-step migration: accept both shapes, emit
// one. Day-2 drops the legacy aliases once every catalog has been rewritten
// and a release cycle has passed. Wire identifiers are never repurposed —
// `kit` and `type` will be removed, not redefined.

// ParsePerson reads a person asset.
func ParsePerson(name string, body []byte, src assetring.Source) (Person, error) {
	var p Person
	if err := yaml.Unmarshal(body, &p); err != nil {
		return Person{}, fmt.Errorf("fleet: person %q: %w", name, err)
	}
	if p.Handle == "" {
		p.Handle = name
	}
	if p.Source == "" {
		p.Source = "local"
	}
	if src != nil {
		p.Ring = src.Ring()
	}
	return p, nil
}

var ParseTool = corefleet.ParseTool

func ParseModel(name string, body []byte, src assetring.Source) (Model, error) {
	return corefleet.ParseModelWithUsageValidation(name, body, src, validateUsage)
}

var ParseAgentFile = corefleet.ParseAgentFile

var Marshal = corefleet.Marshal
