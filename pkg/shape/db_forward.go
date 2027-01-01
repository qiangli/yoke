// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package shape

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

// ErrDatabaseAcceptanceRequired refuses approval of a candidate that adds a
// database migration until the person who may approve accepts it for this one
// change.
var ErrDatabaseAcceptanceRequired = errors.New("shape: changes the database, cannot be undone; explicit acceptance is required for this change before approval")

// ErrApprovedMigrationEdited refuses verification or approval of a candidate
// that modifies or deletes an already-approved migration file.
var ErrApprovedMigrationEdited = errors.New("shape: an already approved migration file may not be edited; add a new migration file instead")

// ErrNoDatabaseChange refuses database-change acceptance on a candidate that
// does not add or edit a recognized database migration.
var ErrNoDatabaseChange = errors.New("shape: candidate has no recognized database migration change to accept")

// DatabaseChange marks a candidate that adds or edits a database migration
// before approval. It names the recognized files, states that bashy recognises
// common migration folders only, and names the project's own migration tool.
type DatabaseChange struct {
	Notice  string   `json:"notice"`
	Files   []string `json:"files"`
	Tool    string   `json:"tool"`
	Scope   string   `json:"scope"`
	Message string   `json:"message"`
}

// DatabaseAcceptance records explicit human acceptance for one specific
// candidate revision's database migration change.
type DatabaseAcceptance struct {
	Rev   string    `json:"rev"`
	Files []string  `json:"files"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

func (c Candidate) hasAcceptedDatabaseChange() bool {
	return c.DatabaseAcceptance != nil && c.Rev != "" && c.DatabaseAcceptance.Rev == c.Rev
}

func buildDatabaseChange(diff shapeverify.MigrationDiff) *DatabaseChange {
	if !diff.Any() && len(diff.Deleted) == 0 {
		return nil
	}
	files := diff.All()
	for _, f := range diff.Deleted {
		files = append(files, f)
	}
	tool := diff.ToolHint()
	var msg string
	if edited := diff.EditedApprovedMessage(); edited != "" {
		msg = fmt.Sprintf("changes the database, cannot be undone (%s); %s. %s.",
			strings.Join(files, ", "), edited, shapeverify.MigrationDetectionLimitation)
	} else {
		msg = fmt.Sprintf("changes the database, cannot be undone (%s); %s. Until bashy can apply a migration itself, apply it with %s — do not treat this change as working without running that tool.",
			strings.Join(files, ", "), shapeverify.MigrationDetectionLimitation, tool)
	}
	return &DatabaseChange{
		Notice:  "changes the database, cannot be undone",
		Files:   files,
		Tool:    tool,
		Scope:   shapeverify.MigrationDetectionLimitation,
		Message: msg,
	}
}

// InspectDatabaseChange computes the DatabaseChange notice between baseRev and
// rev in repoDir, returning nil when no recognized migration files changed.
func InspectDatabaseChange(repoDir, baseRev, rev string) (*DatabaseChange, error) {
	if repoDir == "" || baseRev == "" || rev == "" {
		return nil, nil
	}
	diff, err := shapeverify.DiffMigrations(repoDir, baseRev, rev)
	if err != nil {
		return nil, err
	}
	return buildDatabaseChange(diff), nil
}

func (s Service) candidateRepoDir(c Candidate, dir string) string {
	work := filepath.Join(dir, "work")
	if _, err := os.Stat(filepath.Join(work, ".git")); err == nil {
		return work
	}
	return s.App.SourceDir
}

func (s Service) inspectDatabaseChange(c *Candidate, dir string) (shapeverify.MigrationDiff, error) {
	if c == nil || c.BaseRev == "" || c.Rev == "" || s.isBashy() {
		return shapeverify.MigrationDiff{}, nil
	}
	c.DatabaseScope = shapeverify.MigrationDetectionLimitation
	repoDir := s.candidateRepoDir(*c, dir)
	if repoDir == "" {
		return shapeverify.MigrationDiff{}, nil
	}
	diff, err := shapeverify.DiffMigrations(repoDir, c.BaseRev, c.Rev)
	if err != nil {
		return shapeverify.MigrationDiff{}, err
	}
	c.DatabaseChange = buildDatabaseChange(diff)
	return diff, nil
}

// CheckDatabaseActivation is the single forward guard before any path makes
// another version active. Paths that can ask a person pass accepted; paths
// that cannot (draft Save, repair activation, autonomy) pass nil and a wayOn
// hint naming the path that can ask a person.
func (s Service) CheckDatabaseActivation(repoDir, baseRev, rev string, accepted *DatabaseAcceptance, wayOn string) (*DatabaseChange, error) {
	if s.isBashy() || repoDir == "" || baseRev == "" || rev == "" {
		return nil, nil
	}
	diff, err := shapeverify.DiffMigrations(repoDir, baseRev, rev)
	if err != nil {
		return nil, err
	}
	dc := buildDatabaseChange(diff)
	if msg := diff.EditedApprovedMessage(); msg != "" {
		return dc, fmt.Errorf("%w: %s", ErrApprovedMigrationEdited, msg)
	}
	if diff.Any() && (accepted == nil || rev == "" || accepted.Rev != rev) {
		if wayOn != "" {
			return dc, fmt.Errorf("%w: %s; %s", ErrDatabaseAcceptanceRequired, dc.Message, wayOn)
		}
		return dc, fmt.Errorf("%w: %s", ErrDatabaseAcceptanceRequired, dc.Message)
	}
	return dc, nil
}

// Activate enforces the forward-only database migration guard before calling
// the configured Activator.
func (s Service) Activate(ctx context.Context, req ActivateRequest, accepted *DatabaseAcceptance, wayOn string) (*DatabaseChange, error) {
	repoDir := req.CandidateDir
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		repoDir = req.SourceDir
	}
	dc, err := s.CheckDatabaseActivation(repoDir, req.BaseRev, req.CandidateRev, accepted, wayOn)
	if err != nil {
		return dc, err
	}
	if s.Options.Activator == nil {
		return dc, errors.New("shape: no activator configured")
	}
	return dc, s.Options.Activator.Activate(ctx, req)
}

func (s Service) authorizeDatabaseAcceptance(caller Caller, c Candidate) error {
	if strings.EqualFold(strings.TrimSpace(caller.Tier), "agent") || strings.EqualFold(strings.TrimSpace(caller.Actor), "autonomy") {
		return fmt.Errorf("%w: an agent cannot accept a database change by itself; the person who may approve must accept it", ErrUnauthorized)
	}
	if s.Kind() == "web" {
		return s.AuthorizeApproval(caller, s.candidateActivationPrincipal(c))
	}
	if !s.canReviewSpec(caller, c) {
		return fmt.Errorf("%w: only the person who may approve may accept a database change for %s", ErrUnauthorized, s.App.Name)
	}
	return nil
}

// AcceptDatabaseChange records that the person who may approve accepts this
// one change's irreversible database migration. Agents by themselves and
// callers who cannot approve are refused. Acceptance binds strictly to c.Rev.
func (s Service) AcceptDatabaseChange(ctx context.Context, caller Caller, id string) (Candidate, error) {
	if s.isBashy() {
		return Candidate{}, ErrBashyActivation
	}
	l, e := s.lock(caller)
	if e != nil {
		return Candidate{}, e
	}
	defer l.Release()
	c, d, e := s.loadForDecision(caller, id)
	if e != nil {
		return c, e
	}
	if e := s.authorizeDatabaseAcceptance(caller, c); e != nil {
		return c, e
	}
	if c.Rev == "" || (c.Status != Ready && c.Status != Verified) {
		return c, ErrConflict
	}
	diff, e := s.inspectDatabaseChange(&c, d)
	if e != nil {
		return c, e
	}
	if msg := diff.EditedApprovedMessage(); msg != "" {
		_ = SaveCandidate(d, c)
		return c, fmt.Errorf("%w: %s", ErrApprovedMigrationEdited, msg)
	}
	if !diff.Any() {
		return c, ErrNoDatabaseChange
	}
	by := strings.TrimSpace(caller.Actor)
	if by == "" {
		by = caller.Principal
	}
	c.DatabaseAcceptance = &DatabaseAcceptance{
		Rev:   c.Rev,
		Files: diff.All(),
		By:    by,
		At:    time.Now().UTC(),
	}
	if s.Options.Track != nil {
		if e = s.Options.Track(ctx, &c); e != nil {
			return c, e
		}
	}
	if e = SaveCandidate(d, c); e != nil {
		return c, e
	}
	s.LogDecision(c, "db-accept", "accepted", joinDetail(c.ID, "by "+by+": "+strings.Join(diff.All(), ", ")))
	return c, nil
}
