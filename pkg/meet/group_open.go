package meet

import (
	"context"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

// defaultGroupMember checks group membership against the existing
// circle/group data in pkg/social with the paired account's credential.
// It fails closed: no credential, an unreachable hub, or an account that
// cannot be resolved to an email admits nobody.
func defaultGroupMember(circle, group, account string) bool {
	base, token, _ := fleet.ResolveSocialAccount("", "")
	if token == "" {
		return false
	}
	email := resolveAccountEmail(account)
	if email == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := &social.Client{BaseURL: base, Token: token}
	ok, err := client.IsGroupCircleMember(ctx, circle, group, email)
	return err == nil && ok
}

// resolveAccountEmail maps a seat, profile ID or display name to the email
// the contact book holds for it. An address already shaped like an email,
// and the bare name of a qualified seat address, are resolved through the
// book; anything unresolved returns "".
func resolveAccountEmail(account string) string {
	account = strings.TrimSpace(strings.TrimPrefix(account, "@"))
	if name, _, ok := bus.SplitSeatAddress(account); ok {
		account = name
	}
	if strings.Contains(account, "@") && strings.Contains(account, ".") {
		return strings.ToLower(account)
	}
	cached, err := book.Load("", "")
	if err != nil {
		return ""
	}
	if email, ok := cached.Members[account]; ok && email != "" {
		return strings.ToLower(email)
	}
	if view, err := cached.Find(account); err == nil {
		if email, ok := cached.Members[view.ID]; ok {
			return strings.ToLower(email)
		}
	}
	return ""
}
