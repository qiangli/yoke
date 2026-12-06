package social

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/qiangli/yoke/pkg/social/card"
)

// HomeOutpostEntry formats the owner-card agent name for a product's home outpost.
func HomeOutpostEntry(product, outpost string) string {
	return "agent:" + product + "@" + outpost
}

// HomeOutposts reads product homes from the owner card. The @steward role has no home mapping.
func HomeOutposts(p Profile) (map[string]string, error) {
	homes := make(map[string]string)
	for _, entry := range p.Cards[card.OwnerAudience].Agents {
		name := entry.Name
		if name == "@steward" {
			continue
		}
		seat, named := strings.CutPrefix(name, "agent:")
		product, outpost, _ := strings.Cut(seat, "@")
		if !named || product == "" || outpost == "" || strings.Contains(outpost, "@") ||
			!ValidAgentRole(name) || len(name) > MaxAgentName || strings.IndexFunc(seat, unicode.IsSpace) >= 0 {
			return nil, fmt.Errorf("malformed owner agent %q: expected agent:<product>@<outpost>; run %s", name, removeHomeCommand(name))
		}
		if previous, exists := homes[product]; exists {
			return nil, fmt.Errorf("product %q has duplicate homes %q and %q; run %s", product, HomeOutpostEntry(product, previous), name, removeHomeCommand(name))
		}
		homes[product] = outpost
	}
	return homes, nil
}

var plainHomeArgument = regexp.MustCompile(`^[a-zA-Z0-9_:@.-]+$`)

func removeHomeCommand(name string) string {
	arg := name
	if !plainHomeArgument.MatchString(name) {
		arg = "'" + strings.ReplaceAll(name, "'", `'\''`) + "'"
	}
	if strings.HasPrefix(name, "-") {
		return "bashy profile card agent rm --circle owner --owner-secret NAME -- " + arg
	}
	return "bashy profile card agent rm --circle owner " + arg + " --owner-secret NAME"
}
