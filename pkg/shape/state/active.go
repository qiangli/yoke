// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package state

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrDatabaseAcceptanceRequired refuses a version whose recognized database
// change the person who may approve has not accepted for this one change.
var ErrDatabaseAcceptanceRequired = errors.New("shape: changes the database, cannot be undone; explicit acceptance is required for this change before approval")

// ErrApprovedMigrationEdited refuses a version that modifies or deletes an
// already-approved migration file. No acceptance lifts it.
var ErrApprovedMigrationEdited = errors.New("shape: an already approved migration file may not be edited; add a new migration file instead")

// ErrActiveMoved refuses a Write that would change the version in use.
var ErrActiveMoved = errors.New("shape: the version in use changes only through SetActive")

// DatabaseAcceptance records explicit human acceptance of one revision's
// database change.
type DatabaseAcceptance struct {
	Rev   string    `json:"rev"`
	Files []string  `json:"files"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

// Switch is the record every change of the version in use hands over.
type Switch struct {
	// Repo holds the old and the new version.
	Repo string
	// Base is the version a principal with none recorded runs (the release).
	// It is empty only on a fresh install, where nothing was in use.
	Base string
	// Accepted is the person's acceptance of the new version's database
	// change; nil when nobody accepted one.
	Accepted *DatabaseAcceptance
}

// CheckDatabaseChange is the rule itself: a recognized database change
// between old and rev passes only with an acceptance of exactly rev that names
// every changed file, and an edited approved migration never passes.
func CheckDatabaseChange(repo, old, rev string, accepted *DatabaseAcceptance) (MigrationDiff, error) {
	if old == rev {
		return MigrationDiff{}, nil
	}
	diff, err := DiffMigrations(repo, old, rev)
	if err != nil {
		return diff, fmt.Errorf("shape: database changes could not be checked: %w", err)
	}
	if msg := diff.EditedApprovedMessage(); msg != "" {
		return diff, fmt.Errorf("%w: %s", ErrApprovedMigrationEdited, msg)
	}
	for _, f := range diff.All() {
		if accepted == nil || rev == "" || accepted.Rev != rev || !slices.Contains(accepted.Files, f) {
			return diff, fmt.Errorf("%w: %v; %s", ErrDatabaseAcceptanceRequired, diff.All(), MigrationDetectionLimitation)
		}
	}
	return diff, nil
}

// CheckActive answers, without writing, whether SetActive would refuse rev.
// Callers use it to refuse before they record anything else.
func (s *Store) CheckActive(rev string, rec Switch) error {
	cur, err := s.Read()
	if err != nil {
		return err
	}
	old := cur.ActiveRevision
	if old == "" {
		old = rec.Base
	}
	if old == "" {
		return nil // fresh install: no version was in use
	}
	_, err = CheckDatabaseChange(rec.Repo, old, rev, rec.Accepted)
	return err
}

// SetActive is the one function that writes which version is in use. It
// compares the version on record (not the caller's copy) with rev and refuses
// a recognized database change that rec carries no acceptance for, whoever
// calls. An empty rev retires the app: every recognized file counts as deleted.
func (s *Store) SetActive(st State, rev string, rec Switch) error {
	if err := s.CheckActive(rev, rec); err != nil {
		return err
	}
	st.ActiveRevision = rev
	return s.write(st)
}
