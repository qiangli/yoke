package ask

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// ErrDigestMismatch is returned by Decide when the request changed since the
// preview digest was computed.
var ErrDigestMismatch = errors.New("ask: request changed since the proposal was created")

// ErrProposalExpired is returned by Decide when a confirmed proposal arrived
// after its expiry time.
var ErrProposalExpired = errors.New("ask: proposal expired before the decision was recorded")

// NeedDigestOption is one offered option in the canonical digest payload.
type NeedDigestOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// NeedDigestPayload is the canonical JSON structure hashed by NeedDigest.
// It covers every displayed field of a needs request.
type NeedDigestPayload struct {
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Options     []NeedDigestOption `json:"options"`
	Asker       string             `json:"asker"`
	Risks       []string           `json:"risks"`
	Deadline    string             `json:"deadline"`
}

func needDigestPayload(r Request) NeedDigestPayload {
	if !r.IsNeed() || r.Approval == nil || r.Approval.Need == nil {
		return NeedDigestPayload{Options: []NeedDigestOption{}, Risks: []string{}}
	}
	n := r.Approval.Need
	ctx := DescribeNeed(r)
	desc := ctx.Description
	if ctx.Full != "" {
		desc = ctx.Full
	}
	opts := make([]NeedDigestOption, 0, len(r.Approval.Options))
	for _, o := range r.Approval.Options {
		label := strings.TrimSpace(o.Name)
		if label == "" {
			label = o.ID
		}
		opts = append(opts, NeedDigestOption{ID: o.ID, Label: label})
	}
	asker := strings.TrimSpace(n.From)
	if asker != "" {
		if lbl := strings.TrimSpace(fleet.Labels()(n.From).Text()); lbl != "" {
			asker = lbl
		}
	}
	risks := make([]string, 0, len(n.Risk))
	for _, t := range normTags(n.Risk) {
		if t != "" {
			risks = append(risks, t)
		}
	}
	sort.Strings(risks)
	deadline := ""
	if !n.Deadline.IsZero() {
		deadline = n.Deadline.UTC().Format(time.RFC3339Nano)
	}
	return NeedDigestPayload{
		Title:       n.Title,
		Description: desc,
		Options:     opts,
		Asker:       asker,
		Risks:       risks,
		Deadline:    deadline,
	}
}

// NeedDigest returns the SHA-256 hex digest over the canonical JSON of every
// displayed field of a needs request.
func NeedDigest(r Request) string {
	b, _ := json.Marshal(needDigestPayload(r))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// NeedSnapshot is the live read-only view of one needs request returned to the
// confirmation page and proposal creator.
type NeedSnapshot struct {
	ID            string             `json:"id"`
	Title         string             `json:"title"`
	Description   string             `json:"description"`
	Options       []NeedDigestOption `json:"options"`
	Asker         string             `json:"asker"`
	Risks         []string           `json:"risks"`
	Deadline      string             `json:"deadline,omitempty"`
	DeadlineLocal string             `json:"deadline_local,omitempty"`
	Sprint        string             `json:"sprint,omitempty"`
	State         string             `json:"state"`
	Digest        string             `json:"digest"`
	Expired       bool               `json:"expired,omitempty"`
	Decision      *Decision          `json:"decision,omitempty"`
}

// InspectNeed reads the live record of one needs request without mutating it.
func InspectNeed(idOrPrefix string, now time.Time) (NeedSnapshot, error) {
	r, err := Find(idOrPrefix)
	if err != nil {
		return NeedSnapshot{}, err
	}
	if !r.IsNeed() || r.Approval == nil || r.Approval.Need == nil {
		return NeedSnapshot{}, errors.New("ask: not a needs request")
	}
	p := needDigestPayload(r)
	deadlineLocal := ""
	if !r.Approval.Need.Deadline.IsZero() {
		deadlineLocal = r.Approval.Need.Deadline.In(time.Local).Format("Mon, Jan 2, 2006 at 3:04 PM MST")
	}
	snap := NeedSnapshot{
		ID:            r.ID,
		Title:         p.Title,
		Description:   p.Description,
		Options:       p.Options,
		Asker:         p.Asker,
		Risks:         p.Risks,
		Deadline:      p.Deadline,
		DeadlineLocal: deadlineLocal,
		Sprint:        r.Approval.Sprint,
		State:         NeedState(r, now),
		Digest:        NeedDigest(r),
		Expired:       !r.Expires.IsZero() && now.After(r.Expires),
	}
	if dec, ok := LoadDecision(r.ID); ok {
		d := dec
		snap.Decision = &d
	}
	return snap, nil
}

// SanitizeProposedBy bounds an assistant label to a short single printable line.
func SanitizeProposedBy(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(raw) {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		if n == 64 {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
