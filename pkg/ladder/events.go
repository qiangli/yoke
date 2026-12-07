package ladder

import (
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ladder/blame"
)

// EventSchema identifies the append-only ledger format.
const EventSchema = "bashy-ladder-events-v1"

type EventKind string

const (
	EventKindDelivery   EventKind = "delivery"
	EventKindRegression EventKind = "regression"
	EventKindEstimate   EventKind = "estimate"
	EventKindManage     EventKind = "manage"
	EventKindCert       EventKind = "cert"
	EventKindSeat       EventKind = "seat"
	EventKindCorrection EventKind = "correction"
	// EventKindSeed sets an agent's starting rating for one duty from
	// public data (SeedR/SeedRD). It is a prior, never a rated event.
	EventKindSeed EventKind = "seed"
	// EventKindBand records a computed move for audit; it is not replay input.
	EventKindBand EventKind = "band"
)

// Event is one immutable item in the rating ledger. ID is the stable correction reference.
type Event struct {
	Schema string    `json:"schema,omitempty"`
	ID     string    `json:"id,omitempty"`
	At     time.Time `json:"at"`
	Season int       `json:"season"`
	Kind   EventKind `json:"kind"`
	Agent  string    `json:"agent"`
	// InstanceUUID and FamilyID are optional immutable identity evidence.
	// Old events deliberately leave them empty and continue to rate Agent.
	InstanceUUID    string `json:"instance_uuid,omitempty"`
	FamilyID        string `json:"family_id,omitempty"`
	SelectedBinding string `json:"selected_binding,omitempty"`
	// SeedBand is the applicable prior frozen with a family snapshot. It is
	// deliberately not inferred later from SelectedBinding or a live catalog.
	SeedBand int               `json:"seed_band,omitempty"`
	Duty     Duty              `json:"duty,omitempty"`
	Story    string            `json:"story,omitempty"`
	Points   Points            `json:"points,omitempty"`
	Outcome  float64           `json:"outcome"`
	Blame    blame.Attribution `json:"blame,omitempty"`
	Estimate Points            `json:"estimate,omitempty"`
	Reviewer string            `json:"reviewer,omitempty"`
	// Author is who wrote the story (usually the manager who wrote or split
	// it); a spec-class failure charges the author.
	Author   string `json:"author,omitempty"`
	CapsUsed struct {
		Turns       int `json:"turns"`
		WallSeconds int `json:"wall_seconds"`
	} `json:"caps_used,omitempty"`
	DelegateWallMS int64       `json:"delegate_wall_ms,omitempty"` // Task process wall time for a delegation.
	Cost           float64     `json:"cost,omitempty"`
	Sprint         int         `json:"sprint,omitempty"`
	Score          float64     `json:"score,omitempty"`
	Opponent       Rating      `json:"opponent,omitempty"`
	Supersedes     string      `json:"supersedes,omitempty"`
	Note           string      `json:"note,omitempty"`
	FromBand       int         `json:"from_band,omitempty"`
	ToBand         int         `json:"to_band,omitempty"`
	ModelVersion   string      `json:"model_version,omitempty"`
	Cert           Certificate `json:"cert,omitempty"`
	Provisional    int         `json:"provisional,omitempty"`
	// SeedR and SeedRD are a seed event's starting rating and deviation.
	SeedR  float64 `json:"seed_r,omitempty"`
	SeedRD float64 `json:"seed_rd,omitempty"`
}

// RatingAgent is the rating identity recorded by the event. New attributed
// evidence accumulates under the frozen family configuration; legacy evidence
// retains its original Agent attribution. Delegated runs (genie-delegate:*)
// are scored under their own identity and are never folded into a family
// configuration (such as ycode or the vendor family).
func (e Event) RatingAgent() string {
	if strings.HasPrefix(e.Agent, "genie-delegate:") {
		return e.Agent
	}
	if e.FamilyID != "" && !strings.HasPrefix(e.FamilyID, "genie-delegate:") {
		return e.FamilyID
	}
	return e.Agent
}

func eventKnownKind(k EventKind) bool {
	switch k {
	case EventKindDelivery, EventKindRegression, EventKindEstimate, EventKindManage, EventKindCert, EventKindSeat, EventKindCorrection, EventKindSeed, EventKindBand:
		return true
	}
	return false
}
