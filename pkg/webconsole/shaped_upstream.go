package webconsole

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/shape"
)

type upstreamUpkeep struct {
	ctx      context.Context
	interval time.Duration
	run      func(context.Context)
}

func (s *server) startUpstreamUpkeep() {
	if !s.liveRegistered && !slices.ContainsFunc(s.panels, func(p Panel) bool { return p.ShapedUpstream != "" }) {
		return
	}
	interval := s.opts.Shape.UpstreamInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if raw := os.Getenv("BASHY_SHAPE_UPSTREAM_INTERVAL_SECONDS"); raw != "" {
		if seconds, err := strconv.ParseInt(raw, 10, 32); err == nil && seconds > 0 {
			interval = time.Duration(seconds) * time.Second
		} else {
			slog.Warn("shape: invalid upstream interval; set BASHY_SHAPE_UPSTREAM_INTERVAL_SECONDS=300 before restarting the console")
		}
	}
	s.servers.mu.Lock()
	defer s.servers.mu.Unlock()
	lastFailure := make(map[string]string)
	s.servers.startReaper(s.opts.Shape.serverIdle(), &upstreamUpkeep{
		ctx: s.opts.Ctx, interval: interval,
		run: func(ctx context.Context) { s.pullShapedCopies(ctx, lastFailure) },
	})
}

func (s *server) pullShapedCopies(ctx context.Context, lastFailure map[string]string) {
	current := make(map[string]bool)
	for _, p := range s.currentPanels() {
		if ctx.Err() != nil {
			return
		}
		if p.ShapedUpstream == "" {
			continue
		}
		current[p.Name] = true
		a := s.shapedApp(p)
		caller := shapeCallerContext(a.ownerPrincipal())
		caller.Email = a.opts.Email
		if caller.Email == "" {
			caller.Email = fleet.PairedOwnerEmail()
		}
		service := a.candidateService()
		if service.Options.Notify == nil {
			service.Options.Notify = notifyUpstreamRefusal
		}
		_, err := service.PullUpstream(ctx, caller)
		switch {
		case err == nil:
			delete(lastFailure, p.Name)
		case ctx.Err() == nil && lastFailure[p.Name] != err.Error():
			lastFailure[p.Name] = err.Error()
			slog.Warn("shape: upstream pull needs attention", "app", p.Name, "err", err)
		}
	}
	for name := range lastFailure {
		if !current[name] {
			delete(lastFailure, name)
		}
	}
}

func notifyUpstreamRefusal(_ context.Context, notice shape.Notice) error {
	actor := "shape:" + notice.App
	return room.Emit(room.Event{Type: "notify", Actor: actor, Principal: actor,
		Topic: "shape-upstream", Target: notice.Candidate, Body: notice.Text})
}
