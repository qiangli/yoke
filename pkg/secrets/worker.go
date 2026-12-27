package secrets

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

const workerEnvMarker = "BASHY_WORKER_ENV"
const workerGrantNames = "BASHY_WORKER_GRANTED_NAMES"

// WorkerEnv strips inherited credentials, projects the selected model's
// contract, and reports withheld names once. A nil notice suppresses reporting
// for probes. A nil parent disables operator grants for restricted launches. Model and
// subscription contracts declare their own provider credential names.
func WorkerEnv(agent string, base, parent, names []string, aliases map[string][]string, notice io.Writer) []string {
	vault := VaultEnvNames()
	worker := IsWorkerEnvironment(parent) || IsWorkerEnvironment(base)
	explicit := map[string]bool{}
	previouslyGranted := map[string]bool{}
	for _, pair := range append(slices.Clone(parent), base...) {
		key, value, _ := strings.Cut(pair, "=")
		if key == workerGrantNames {
			for name := range strings.SplitSeq(value, ",") {
				if validEnvName(name) {
					previouslyGranted[name] = true
				}
			}
		}
	}
	warnUnnamedGrant := false
	if !worker {
		for _, pair := range parent {
			key, value, _ := strings.Cut(pair, "=")
			if key != AllowAgentSecretsEnv {
				continue
			}
			if strings.TrimSpace(value) == "1" {
				warnUnnamedGrant = true
				continue
			}
			for _, name := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				if !strings.EqualFold(name, AllowAgentSecretsEnv) && !strings.EqualFold(name, workerEnvMarker) &&
					!strings.EqualFold(name, workerGrantNames) && validEnvName(name) {
					explicit[name] = true
				}
			}
		}
	}
	permitted := func(name string) bool {
		name = strings.TrimSpace(name)
		if explicit[name] {
			return true
		}
		upper := strings.ToUpper(name)
		return !strings.HasPrefix(upper, "BASHY_") && !strings.HasPrefix(upper, "CLOUDBOX_") &&
			upper != "DHNT_FLEET_COORD_TOKEN" && upper != "DHNT_API_KEY"
	}

	out := make([]string, 0, len(base))
	withheld := map[string]bool{}
	for _, pair := range base {
		name, _, _ := strings.Cut(pair, "=")
		if name == workerEnvMarker || name == workerGrantNames || strings.EqualFold(name, AllowAgentSecretsEnv) {
			continue
		}
		if isCredentialName(vault, name) || previouslyGranted[name] || explicit[name] {
			withheld[name] = true
			continue
		}
		out = append(out, pair)
	}
	project := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !permitted(name) })
	for name := range explicit {
		project = append(project, name)
	}
	allowedAliases := make(map[string][]string, len(aliases))
	for name, sources := range aliases {
		if permitted(name) {
			allowedAliases[name] = slices.DeleteFunc(slices.Clone(sources), func(source string) bool { return !permitted(source) })
		}
	}
	out = ProjectAgentEnvFor(agent, out, parent, project, allowedAliases)
	granted := map[string]bool{}
	for _, pair := range out {
		name, _, _ := strings.Cut(pair, "=")
		delete(withheld, name)
		delete(previouslyGranted, name)
		if explicit[name] {
			granted[name] = true
		}
	}
	for name := range previouslyGranted {
		delete(withheld, name)
	}
	if warnUnnamedGrant && notice != nil {
		fmt.Fprintln(notice, "bashy: BASHY_ALLOW_AGENT_SECRETS wants variable names. The owner sets BASHY_ALLOW_AGENT_SECRETS=NAME when starting the agent.")
	}
	reportWorkerNames(notice, "withheld", withheld)
	reportWorkerNames(notice, "granted", granted)
	reportWorkerNames(notice, "dropped", previouslyGranted)
	out = append(out, workerEnvMarker+"=1")
	if len(granted) > 0 {
		out = append(out, workerGrantNames+"="+strings.Join(slices.Sorted(maps.Keys(granted)), ","))
	}
	return out
}

func IsWorkerEnvironment(env []string) bool {
	return slices.Contains(env, workerEnvMarker+"=1")
}

// ReportDroppedWorkerGrants accounts for a stricter launch policy applied
// after the operator's named grants were projected.
func ReportDroppedWorkerGrants(before, after []string, notice io.Writer) []string {
	dropped := map[string]bool{}
	kept := []string{}
	for _, pair := range before {
		value, ok := strings.CutPrefix(pair, workerGrantNames+"=")
		if !ok {
			continue
		}
		for name := range strings.SplitSeq(value, ",") {
			if !validEnvName(name) {
				continue
			}
			if slices.ContainsFunc(after, func(pair string) bool { return strings.HasPrefix(pair, name+"=") }) {
				kept = append(kept, name)
			} else {
				dropped[name] = true
			}
		}
	}
	reportWorkerNames(notice, "dropped", dropped)
	after = slices.DeleteFunc(after, func(pair string) bool { return strings.HasPrefix(pair, workerGrantNames+"=") })
	if len(kept) > 0 {
		after = append(after, workerGrantNames+"="+strings.Join(kept, ","))
	}
	return after
}

func reportWorkerNames(notice io.Writer, action string, names map[string]bool) {
	if notice != nil && len(names) > 0 {
		fmt.Fprintf(notice, "bashy: %s worker environment variables: %s\n", action, strings.Join(slices.Sorted(maps.Keys(names)), ", "))
	}
}

func validEnvName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_')
	}) == -1
}

func isCredentialName(vault map[string]struct{}, name string) bool {
	if strings.EqualFold(name, "SSH_AUTH_SOCK") {
		return false
	}
	_, declared := vault[name]
	return declared || looksLikeCredential(name)
}
