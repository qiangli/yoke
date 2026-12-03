package weave

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

// GatewayContactsReachTool identifies the approved Herald write on the pull route.
const GatewayContactsReachTool = "contacts_reach"

func gatewayContactsReachArgv(argv []string) bool {
	return len(argv) == 6 &&
		slices.Equal(argv[:5], []string{"contacts", "reach", "--json", "--herald", "--"}) &&
		strings.TrimSpace(argv[5]) != "" && len(argv[5]) <= social.MaxItemLen
}

func executeGatewayContactsReach(ctx context.Context, argv []string) (string, int, bool) {
	if !gatewayContactsReachArgv(argv) {
		return "invalid contacts_reach approval arguments", 126, true
	}
	if ctx.Err() != nil {
		return "contact registration cancelled", 1, true
	}
	route, err := contacts.Reach(book.WithGatewayAgent(ctx), "", "", strings.TrimSpace(argv[5]), true, nil)
	if err != nil {
		var refusal *book.ScopeError
		if errors.As(err, &refusal) {
			return refusal.Error(), 1, true
		}
		return "could not register the contact's A2A card", 1, true
	}
	out, err := json.Marshal(route)
	if err != nil {
		return "could not encode the contact route", 1, true
	}
	return string(out), 0, true
}
