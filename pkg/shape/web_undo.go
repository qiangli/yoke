package shape

import (
	"context"
	"errors"

	"github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

// WebUndo restores the previous active version on the web app's activation line.
func (s Service) WebUndo(ctx context.Context, caller Caller, runner verify.Runner, reason string) (src.ActivateResult, error) {
	if s.Kind() != "web" || s.ProfilePage() != nil {
		return src.ActivateResult{}, errors.New("shape: web history undo requires a regular web app")
	}
	if err := s.validate(caller); err != nil {
		return src.ActivateResult{}, err
	}
	principal := s.QueuePrincipal(caller.Principal)
	if err := s.AuthorizeApproval(caller, principal); err != nil {
		return src.ActivateResult{}, err
	}
	home, err := s.home()
	if err != nil {
		return src.ActivateResult{}, err
	}
	return src.UndoSealed(ctx, home, s.App.Name, principal, src.RestoreSealedOptions{
		Runner: runner, Reason: reason, Actor: caller.Principal,
	})
}
