package weave

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/telemetry"
)

// Sprint lifecycle events recorded in the OTel trace store.
//
// One event has one source: each event below is emitted exactly once, by the
// sprint verb that writes its board line. The verbs and their events:
//
//	action          verb (board line)              seats filled
//	dispatch        sprint assign                   conductor, worker
//	claim           sprint claim                    conductor, worker
//	submit          sprint submit                   conductor, worker, reviewer
//	review-start    sprint review                   conductor, worker, reviewer
//	review-verdict  sprint review-result            conductor, worker, reviewer
//	accept          sprint accept                   conductor, worker, reviewer
//	merge           sprint merge                    conductor, worker, reviewer
//	end             sprint end                      conductor
//	stall-flagged   sprint reassign (stalled run)   conductor, worker
//	stall-acted-on  sprint reassign (reassignment)  conductor, worker
//	question        sprint comment --kind blocker   conductor (author)
//	answer          sprint comment (reply)          conductor (author)
//	lease-taken     sprint take                     conductor (holder)
//	lease-released  sprint handoff                  conductor (holder)
//
// Convention: the published OpenTelemetry CICD semantic conventions name the
// pipeline and the task (verified against the spec; CICD is still in
// development, so no schema URL is pinned):
//
//	cicd.pipeline.name        the pipeline: "bashy-sprint"
//	cicd.pipeline.run.id      the sprint number (the run of the pipeline)
//	cicd.pipeline.task.name   the story id (the task in the run)
//	cicd.pipeline.action.name the event verb above (Opt-In action name)
//	cicd.pipeline.task.run.result  success|failure, on verdict/merge/fail outcomes
//
// Seats have no published concept, so the tool and model in each seat are
// bashy.* attributes, resolved from the fleet catalog at emission:
//
//	bashy.seat.<role>.name / .tool / .model   role = conductor|worker|reviewer
//
// Spans carry references only — sprint and story ids, seat names, tools,
// models, results. No free text: bodies, evidence and verdict notes stay on
// the board, never in attributes.
const (
	sprintPipelineName = "bashy-sprint"

	sprintActionDispatch      = "dispatch"
	sprintActionClaim         = "claim"
	sprintActionSubmit        = "submit"
	sprintActionReviewStart   = "review-start"
	sprintActionReviewVerdict = "review-verdict"
	sprintActionAccept        = "accept"
	sprintActionMerge         = "merge"
	sprintActionEnd           = "end"
	sprintActionStallFlagged  = "stall-flagged"
	sprintActionStallActedOn  = "stall-acted-on"
	sprintActionQuestion      = "question"
	sprintActionAnswer        = "answer"
	sprintActionLeaseTaken    = "lease-taken"
	sprintActionLeaseRelease  = "lease-released"
)

// sprintEventSeats carries the tool and model in each seat, resolved from
// agent names at emission. Empty names stay empty: an unattended seat is a
// fact, not a lookup failure.
type sprintEventSeats struct {
	conductor, worker, reviewer string
}

// sprintSeatRef resolves one seat to its name, tool and model attributes.
func sprintSeatRef(role, name string) []attribute.KeyValue {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	attrs := []attribute.KeyValue{attribute.String("bashy.seat."+role+".name", name)}
	if tool, model := sprintSeatBinding(name); tool != "" || model != "" {
		if tool != "" {
			attrs = append(attrs, attribute.String("bashy.seat."+role+".tool", tool))
		}
		if model != "" {
			attrs = append(attrs, attribute.String("bashy.seat."+role+".model", model))
		}
	}
	return attrs
}

// sprintSeatBinding resolves an agent name to its bound tool and model from
// the fleet catalog. Unknown names resolve to nothing: the seat name is
// still recorded, the binding just stays blank.
func sprintSeatBinding(name string) (tool, model string) {
	defer func() {
		// The catalog reads local registry state; a broken registry must
		// never fail the verb that asked for an event.
		_ = recover()
	}()
	cat := fleetCatalog()
	if cat == nil {
		return "", ""
	}
	canonical, kind, err := cat.ResolvePrincipal(strings.TrimSpace(name))
	if err != nil || kind != fleet.KindAgent {
		return "", ""
	}
	if a, ok := cat.Agent(canonical); ok {
		return a.Tool, a.Model
	}
	return "", ""
}

// emitSprintAssignEvent maps the assign record kinds to lifecycle events.
// "assign", "assign-script" and worker "fallback" dispatch a worker;
// "review-assign" and reviewer "fallback" start a review. Other kinds
// (launches, heartbeats) are board bookkeeping, not lifecycle.
func emitSprintAssignEvent(ctx context.Context, s *weaveStory, kind string, event sprintAssignEvent) {
	agent := event.ChosenAgent
	if agent == "" {
		agent = event.Agent
	}
	switch {
	case kind == "assign" || kind == "assign-script" || (kind == "fallback" && event.Seat != "review"):
		emitSprintEvent(ctx, s.ID, event.Story, sprintActionDispatch,
			sprintEventSeats{conductor: s.Owner, worker: agent}, "")
	case kind == "review-assign" || (kind == "fallback" && event.Seat == "review"):
		emitSprintEvent(ctx, s.ID, event.Story, sprintActionReviewStart,
			sprintEventSeats{conductor: s.Owner, reviewer: agent}, "")
	}
}

// sprintCommentAction maps a story comment to the question/answer lifecycle.
// A blocker comment asks; a later comment by someone else answers the open
// blocker. Plain notes, progress and decisions are board text, not lifecycle,
// and emit nothing.
func sprintCommentAction(s *weaveStory, kind, author string) string {
	if kind == "blocker" {
		return sprintActionQuestion
	}
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.Kind == "blocker" && !strings.EqualFold(strings.TrimSpace(c.Author), strings.TrimSpace(author)) {
			return sprintActionAnswer
		}
	}
	return ""
}

// emitSprintEvent records one sprint lifecycle event in the OTel trace store.
// It is called where the verb writes its board line, exactly once per state
// change, and it never fails the verb: telemetry is optional, and a lost
// event must not block the sprint.
func emitSprintEvent(ctx context.Context, sprintID int64, storyID, action string, seats sprintEventSeats, result string) {
	attrs := []attribute.KeyValue{
		attribute.String("cicd.pipeline.name", sprintPipelineName),
		attribute.String("cicd.pipeline.run.id", fmt.Sprintf("%d", sprintID)),
		attribute.String("cicd.pipeline.action.name", action),
	}
	if storyID = strings.TrimSpace(storyID); storyID != "" {
		attrs = append(attrs, attribute.String("cicd.pipeline.task.name", storyID))
	}
	attrs = append(attrs, sprintSeatRef("conductor", seats.conductor)...)
	attrs = append(attrs, sprintSeatRef("worker", seats.worker)...)
	attrs = append(attrs, sprintSeatRef("reviewer", seats.reviewer)...)
	if result = strings.TrimSpace(result); result != "" {
		attrs = append(attrs, attribute.String("cicd.pipeline.task.run.result", result))
	}
	telemetry.RecordEvent(ctx, action+" sprint-"+fmt.Sprintf("%d", sprintID), attrs...)
}
