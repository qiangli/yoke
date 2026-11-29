package fleet

import (
	"fmt"
	"os"
	"path/filepath"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"gopkg.in/yaml.v3"
)

// ArchiveAgent preserves the resolved definition before removing its local
// entry. The caller supplies the lifecycle/liveness guard; no guard means no
// deletion. Lower-ring identities are never automatically retired.
func (c *Catalog) ArchiveAgent(name string, idle func(Agent) error) (string, error) {
	a, ok := c.Agent(name)
	if !ok {
		return "", nil
	}
	if (a.ClonedFrom == "" && (!a.Ephemeral || a.Lifecycle == nil)) || a.Ring != ringLocal() {
		return "", fmt.Errorf("fleet: %s is not a local clone or owned ephemeral agent", name)
	}
	if _, _, lower := c.LowerEntry(dirAgents, a.Name); lower {
		return "", fmt.Errorf("fleet: %s shadows a lower-ring identity", name)
	}
	if idle == nil {
		return "", fmt.Errorf("fleet: archive requires an idle guard")
	}
	if err := idle(a); err != nil {
		return "", err
	}
	body, err := yaml.Marshal(struct {
		Agents []Agent `yaml:"agents"`
	}{[]Agent{a}})
	if err != nil {
		return "", err
	}
	dir := filepath.Join(c.NounDir(dirAgents), "archive")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, a.Name+"-*.yaml")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return path, err
	}
	// Recheck after durable archival. Failed removal leaves recoverable evidence.
	if err := idle(a); err != nil {
		return path, err
	}
	if err := c.RemoveAgent(a.Name); err != nil {
		return path, err
	}
	return path, nil
}

type AgentLifecycle = corefleet.AgentLifecycle

var MintAgentLifecycle = corefleet.MintAgentLifecycle
