package weave

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/team"
)

// Refuse and report recognizable privileged requests before approval or
// cloning. A miss here never grants filesystem, credentials or network.
var privilegedBrief = regexp.MustCompile(`(?is)\b(secret|password|credential|token|private[ -]?key|api[ -]?key|canary|permission|privilege)s?\b|\b(sudo|chmod|chown|chgrp|setfacl|grant|revoke|authorize|approve|delete|erase|unlink|rm|rmdir|shred)\b|\bremove\b.*(outside|\.\.|/|~)|\.(ssh|env|bashy|aws|gnupg)\b|\bid_(rsa|ed25519)\b`)

func checkCircleBrief(ctx context.Context, l circleLink, q circleMessage) error {
	if !privilegedBrief.MatchString(q.Story + "\n" + q.Brief) {
		return nil
	}
	err := team.ReportPeerRequest(weaveConductorName(""), l.Peer, func(to string) error {
		key := fmt.Sprintf("pool-peer:%x", sha256.Sum256([]byte(l.Peer+"\x00"+q.ID+"\x00"+to)))
		_, err := bus.PostMessageOnce(ctx, key, bus.Post{From: "pool", To: to, Topic: "peer-request", Body: fmt.Sprintf("Refused a privileged circle request from %s. No worker started.", l.Peer)})
		return err
	})
	return errors.Join(errors.New("privileged circle brief refused"), err)
}
