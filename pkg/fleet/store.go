package fleet

import (
	"os"
	"path/filepath"
	"strings"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
)

// ext is the on-disk extension of every fleet entry. One file per entry,
// and the file's bytes are the asset Content blob verbatim.
const ext = ".yaml"

// Noun directory names, used for both the local store and shared dirs.
const (
	dirTools    = "tools"
	dirModels   = "models"
	dirAgents   = "agents"
	dirPeople   = "people"
	dirHosts    = "hosts"
	dirCommands = "commands"
	dirApps     = "apps"
	dirPlans    = "plans"
	dirServices = "services"
	dirRosters  = "rosters"

	dirResources     = "resources"
	dirResourceKinds = "resourcekinds"
)

// NounDir resolves a noun's local store directory.
//
// The service ring additionally falls back to $BASHY_HOME/services (ahead
// of the generic root) when $BASHY_FLEET_DIR is unset: a unit's enabled
// flag is written here and read back by bashy supervisord, and the two must
// resolve the same file. Without this, a process given only $BASHY_HOME
// (the sandbox a test or an isolated run sets) wrote through to the
// operator's real ~/.config/bashy/services while supervisord — isolated the
// same way — read $BASHY_HOME/service/supervisord.sock, so neither saw the
// other's state.
func NounDir(root, noun string) string {
	if k, ok := kindByDir(noun); ok && k.DirEnv != "" {
		if d := os.Getenv(k.DirEnv); d != "" {
			return d
		}
	}
	if noun == dirServices && os.Getenv("BASHY_FLEET_DIR") == "" {
		if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
			return filepath.Join(h, dirServices)
		}
	}
	return filepath.Join(root, noun)
}

// SeedsEnv is the switch that drops the seeded model + agent roster and
// third-party tool contracts from the embedded ring. Only first-party builtin
// tools (ycode/genie) and other mechanism kinds survive seeds-off (`off`).
// An org that wants its hosts to see only the catalog it publishes (`sync`)
// or mounts ($BASHY_*_PATH) sets it to `off`; the test ring sets it to
// `roster` so a fixture roster is the whole roster while tool contracts stay
// embedded.
const SeedsEnv = "BASHY_FLEET_SEEDS"

// seedsOff reports whether the seeded roster is switched off for this process.
func seedsOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SeedsEnv))) {
	case "off", "none", "0", "false", "no", "roster":
		return true
	}
	return false
}

// toolSeedsOff reports whether third-party tool contracts are dropped from
// the embedded ring. BASHY_FLEET_SEEDS=off (or none, 0, false, no) drops them;
// BASHY_FLEET_SEEDS=roster keeps them for the test fixture ring.
func toolSeedsOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(SeedsEnv))) {
	case "off", "none", "0", "false", "no":
		return true
	}
	return false
}

// sharedDirs returns the read-only shared catalog dirs for a noun.
func sharedDirs(noun string) []string {
	k, ok := kindByDir(noun)
	if !ok || k.PathEnv == "" {
		return nil
	}
	var out []string
	for _, d := range filepath.SplitList(os.Getenv(k.PathEnv)) {
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

var DefaultRoot = corefleet.DefaultRoot
