package weave

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/hostauth"
)

var answerHexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// TodayAnswerRequest is the closed operation for listing waiting questions, or
// inspecting or confirming one needs request, over the transient owner channel. No command line or identity
// override is accepted.
type TodayAnswerRequest struct {
	Op         string `json:"op"`
	RequestID  string `json:"request_id"`
	Verdict    string `json:"verdict,omitempty"`
	OptionID   string `json:"option_id,omitempty"`
	Digest     string `json:"digest,omitempty"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	ProposedBy string `json:"proposed_by,omitempty"`
}

// TodayAnswerReply is the structured answer returned by today_answer.
type TodayAnswerReply struct {
	OK    bool              `json:"ok"`
	Op    string            `json:"op"`
	Code  string            `json:"code,omitempty"`
	Error string            `json:"error,omitempty"`
	Need  *ask.NeedSnapshot `json:"need,omitempty"`
	// Needs and More answer "list": the newest question the person may answer,
	// and how many others of theirs wait.
	Needs    []ask.NeedSnapshot `json:"needs,omitempty"`
	More     int                `json:"more,omitempty"`
	Decision *ask.Decision      `json:"decision,omitempty"`
}

func (q TodayAnswerRequest) Valid() bool {
	if q.Op == "list" {
		return q == TodayAnswerRequest{Op: "list"}
	}
	if strings.TrimSpace(q.RequestID) == "" || len(q.RequestID) > 128 {
		return false
	}
	switch q.Op {
	case "inspect":
		return q.Verdict == "" && q.OptionID == "" && q.Digest == "" && q.ExpiresAt == "" && q.ProposedBy == ""
	case "confirm":
		if q.Verdict != ask.VerdictAllow && q.Verdict != ask.VerdictDeny {
			return false
		}
		if len(q.OptionID) > 128 || len(q.ProposedBy) > 128 {
			return false
		}
		if !answerHexDigest.MatchString(strings.ToLower(q.Digest)) {
			return false
		}
		if _, err := time.Parse(time.RFC3339, q.ExpiresAt); err != nil {
			return false
		}
		return true
	}
	return false
}

// validTodayAnswerDirective enforces that only a fresh, transient owner
// directive carrying the exact closed today_answer envelope can execute.
func validTodayAnswerDirective(ev Event, d gatewayDirective, owner string) bool {
	id, err := uuid.Parse(d.TaskID)
	age := time.Since(ev.Created)
	if ev.Kind != "directive" || err != nil || id.Version() != 8 || id[7] != 0x74 || d.IdempotencyKey != d.TaskID || age > 30*time.Second || age < -5*time.Second ||
		owner == "" || !strings.EqualFold(ev.Author, owner) || d.Verb != "run" || d.Args.Tool != "today_answer" || len(d.Args.Argv) != 0 || d.Args.Answer == nil || !d.Args.Answer.Valid() {
		return false
	}
	var wire struct {
		Args map[string]json.RawMessage `json:"args"`
	}
	if json.Unmarshal(ev.Detail, &wire) != nil || len(wire.Args) != 2 || wire.Args["tool"] == nil || wire.Args["answer"] == nil {
		return false
	}
	return ev.ID == uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+ev.Author+":"+d.TaskID)).String()
}

func (g *gatewayConductor) todayAnswer(ctx context.Context, ev Event, d gatewayDirective) error {
	if !validTodayAnswerDirective(ev, d, fleet.PairedOwnerEmail()) {
		return errTodayRefused
	}
	if admitted, owner := g.admission(ctx, "bashy-mcp", ev.Author); !admitted || !owner {
		return errTodayRefused
	}
	human, err := hostauth.CurrentUser()
	if err != nil || human == "" {
		return errTodayRefused
	}
	q := *d.Args.Answer
	reply := executeTodayAnswer(q, human)
	body, err := json.Marshal(reply)
	if err != nil || len(body) > 1<<20 {
		return errTodayRefused
	}
	if err := g.emit(ctx, d.TaskID, "result", map[string]any{"text": string(body), "exit": 0}); err != nil {
		return errors.New("Today answer reply unavailable")
	}
	return nil
}

func executeTodayAnswer(q TodayAnswerRequest, human string) TodayAnswerReply {
	now := time.Now().UTC()
	switch q.Op {
	case "list":
		return listTodayNeeds(now, human)
	case "inspect":
		// An id, prefix or key names a request; it does not say who may read it.
		// Another person's answers exactly as a missing one does.
		req, err := ask.Find(q.RequestID)
		if err == nil {
			err = ask.CheckHumanDecider(req, human)
		}
		var snap ask.NeedSnapshot
		if err == nil {
			snap, err = ask.InspectNeed(req.ID, now)
		}
		if err != nil {
			return TodayAnswerReply{OK: false, Op: "inspect", Code: "not_found", Error: "request not found"}
		}
		return TodayAnswerReply{OK: true, Op: "inspect", Need: &snap}
	case "confirm":
		exp, err := time.Parse(time.RFC3339, q.ExpiresAt)
		if err != nil {
			return TodayAnswerReply{OK: false, Op: "confirm", Code: "invalid", Error: "invalid expiry"}
		}
		// The owner check comes before Decide, whose expiry and digest
		// refusals carry the stored decision: another person's request
		// answers exactly as a missing one does, whatever its state.
		req, err := ask.Find(q.RequestID)
		if err != nil || ask.CheckHumanDecider(req, human) != nil {
			return TodayAnswerReply{OK: false, Op: "confirm", Code: "not_found", Error: "request not found"}
		}
		d := ask.Decision{
			Verdict:    q.Verdict,
			OptionID:   strings.TrimSpace(q.OptionID),
			ProposedBy: strings.TrimSpace(q.ProposedBy),
		}
		if _, err := ask.Decide(req.ID, d, ask.DecideOpts{
			Via:        ask.ViaBoard,
			Caller:     ask.Caller{Human: human},
			NeedDigest: strings.ToLower(strings.TrimSpace(q.Digest)),
			ExpiresAt:  exp,
		}); err != nil {
			code := "invalid"
			switch {
			case errors.Is(err, ask.ErrDecided):
				code = "already_decided"
			case errors.Is(err, ask.ErrDigestMismatch):
				code = "digest_mismatch"
			case errors.Is(err, ask.ErrProposalExpired):
				code = "expired"
			case errors.Is(err, ask.ErrNotYours):
				code = "forbidden"
			}
			reply := TodayAnswerReply{OK: false, Op: "confirm", Code: code, Error: err.Error()}
			if dec, ok := ask.LoadDecision(req.ID); ok {
				cp := dec
				reply.Decision = &cp
			}
			return reply
		}
		dec, _ := ask.LoadDecision(req.ID)
		return TodayAnswerReply{OK: true, Op: "confirm", Decision: &dec}
	default:
		return TodayAnswerReply{OK: false, Op: q.Op, Code: "invalid", Error: "unsupported op"}
	}
}

// listTodayNeeds returns what the hosted chat may offer human for an answer:
// the newest such question and the number of the others. A report asks nothing,
// a steward start question takes a second step on Allow that only this
// computer's own page does, and another person's question is not theirs to see.
func listTodayNeeds(now time.Time, human string) TodayAnswerReply {
	pending, err := ask.PendingNeeds()
	if err != nil {
		return TodayAnswerReply{OK: false, Op: "list", Code: "unavailable", Error: "requests could not be read"}
	}
	slices.SortStableFunc(pending, func(a, b ask.Request) int { return b.Created.Compare(a.Created) })
	reply := TodayAnswerReply{OK: true, Op: "list"}
	for _, r := range pending {
		if ask.CheckHumanDecider(r, human) != nil || r.IsReport() || strings.HasPrefix(r.Approval.Need.Key, "steward-start:") {
			continue
		}
		snap, err := ask.InspectNeed(r.ID, now)
		if err != nil || snap.Expired || snap.Decision != nil {
			continue
		}
		if len(reply.Needs) == 0 {
			reply.Needs = []ask.NeedSnapshot{snap}
		} else {
			reply.More++
		}
	}
	return reply
}
