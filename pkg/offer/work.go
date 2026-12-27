package offer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/broker"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

// Work commands take one typed JSON object on stdin. Neither the launch
// target nor its actor comes from the caller's argument map.
func runWork(ctx context.Context, rec broker.OfferRecord, args map[string]any) (json.RawMessage, any, error) {
	caller, ok := coopauth.CallerFromOffer(ctx)
	if !ok || caller.User == "" || (caller.Relation != coopauth.RelOwner && caller.Relation != coopauth.RelMember) || rec.Audience.Owner && caller.Relation != coopauth.RelOwner {
		return nil, nil, errors.New("signed account required. Run bashy login")
	}
	cat := fleet.New()
	cmd, ok := cat.Command(rec.Name)
	if !ok || !slices.Equal(cmd.Exec, []string{"bashy", "remote", "work", "invoke", rec.Name}) || cat.InternalOfferName(rec.Name) != nil {
		return nil, nil, errors.New("work command unavailable. Check bashy offer list")
	}
	self := os.Getenv("BASHY_SELF")
	argv := cmd.Argv(self, "", nil)
	child := exec.CommandContext(ctx, argv[0], argv[1:]...)
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, nil, err
	}
	child.Stdin = bytes.NewReader(raw)
	for _, pair := range secrets.WorkerEnv("", os.Environ(), nil, nil, nil, os.Stderr) {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(key) {
		case "BASHY_FLEET_TOKEN", "BASHY_API_KEY", "BASHY_SPRINT_LEASE_TOKEN", "BASHY_OFFER_USER", "BASHY_OFFER_RELATION", "BASHY_WORK_SET":
			continue
		}
		child.Env = append(child.Env, pair)
	}
	child.Env = append(child.Env, "BASHY_OFFER_USER="+caller.User, "BASHY_OFFER_RELATION="+caller.Relation, "BASHY_WORK_SET="+rec.WorkSet)
	out, err := child.Output()
	if err != nil || !json.Valid(out) {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errors.New("work request refused. Check bashy remote list")
	}
	return json.RawMessage(out), nil, nil
}
