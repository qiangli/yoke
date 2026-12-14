package weave

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/spf13/cobra"
)

type sprintPoolKey struct{}
type poolOpener func(context.Context) (*agentpool.Pool, error)

// WithSprintPool keeps the host observation and PTY backend outside weave.
func WithSprintPool(open poolOpener) SprintOption {
	return func(cmd *cobra.Command) {
		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		cmd.SetContext(context.WithValue(ctx, sprintPoolKey{}, open))
	}
}
func openSprintPool(cmd *cobra.Command) (*agentpool.Pool, error) {
	open, _ := cmd.Root().Context().Value(sprintPoolKey{}).(poolOpener)
	if open == nil {
		return nil, fmt.Errorf("dispatcher unavailable; use bashy fleet pool status")
	}
	return open(cmd.Context())
}
func leaseSprintSeat(cmd *cobra.Command, id int64, to, vendor string) (agentpool.Session, error) {
	band := strings.ToUpper(strings.TrimPrefix(to, "band:"))
	if len(band) != 2 || band[0] != 'L' || band[1] < '1' || band[1] > '5' {
		return agentpool.Session{}, fmt.Errorf("invalid band %q; use --to band:L4", to)
	}
	repo, err := os.Getwd()
	if err != nil {
		return agentpool.Session{}, err
	}
	p, err := openSprintPool(cmd)
	if err != nil {
		return agentpool.Session{}, err
	}
	return p.Lease(cmd.Context(), agentpool.Request{Sprint: id, Role: "manager", Vendor: vendor, Repo: repo, Band: int(band[1] - '0')})
}
func releaseSprintSeat(cmd *cobra.Command, lease string) error {
	if lease == "" {
		return nil
	}
	p, err := openSprintPool(cmd)
	if err != nil {
		return err
	}
	if err := p.Release(context.WithoutCancel(cmd.Context()), lease); err != nil {
		return fmt.Errorf("recycling sprint seat: %w; check bashy fleet pool status", err)
	}
	return nil
}
