package role

import "time"

// SprintSeat is the sprint board's current view of a conductor seat.
type SprintSeat struct {
	Column string
	// LastWrite is keyed by stamped session, never an unverified author label.
	LastWrite map[string]time.Time `json:"-"`
	// Activity orders sprints by thread activity, independent of authorship.
	Activity time.Time `json:"-"`

	Transfer                                                  string
	Open                                                      bool
	Title, Reviewer, ReviewerSession, ReviewerStart, Assigned string
	Number                                                    int64
	Epic                                                      string
	Owner                                                     string // durable manager name, retained after lease release
	Ended                                                     bool
	Successor                                                 string
	Holder                                                    string
	HolderInstance                                            string
	Liveness                                                  Liveness
}

// SprintSeats is provided by weave, which owns the sprint board. It includes
// vacant seats so roles grafted to a sprint survive a conductor handoff.
var SprintSeats func(time.Time) ([]SprintSeat, error)

// SprintProgress reads one sprint on demand. Listing seats stays inexpensive.
var SprintProgress func(int64) string
