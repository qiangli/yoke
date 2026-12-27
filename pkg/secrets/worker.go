package secrets

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// WorkerEnv strips inherited credentials, projects the selected model's
// contract, and reports withheld names once. A nil notice suppresses reporting
// for probes. A nil parent disables operator grants for restricted launches. Model and
// subscription contracts declare their own provider credential names.
func WorkerEnv(agent string, base, parent, names []string, aliases map[string][]string, notice io.Writer) []string {
	vault := VaultEnvNames()
	explicit := map[string]bool{}
	for _, pair := range parent {
		key, value, _ := strings.Cut(pair, "=")
		if key != AllowAgentSecretsEnv {
			continue
		}
		for _, name := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			if !strings.EqualFold(name, AllowAgentSecretsEnv) {
				explicit[name] = true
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
		if strings.EqualFold(name, AllowAgentSecretsEnv) {
			continue
		}
		if isCredentialName(vault, name) {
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
	for _, pair := range out {
		name, _, _ := strings.Cut(pair, "=")
		delete(withheld, name)
	}
	if notice != nil && len(withheld) > 0 {
		fmt.Fprintf(notice, "bashy: withheld worker environment variables: %s\n", strings.Join(slices.Sorted(maps.Keys(withheld)), ", "))
	}
	return out
}

func isCredentialName(vault map[string]struct{}, name string) bool {
	_, declared := vault[name]
	return declared || looksLikeCredential(name)
}
