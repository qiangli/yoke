// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package src

import (
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

type dbMigrationChange struct {
	rev   string
	req   string
	files []string
}

// checkForwardOnly refuses any undo or restore that crosses a change which
// added or modified a database migration. Restoring a later non-database
// change (even with an older database change behind it) remains allowed.
func checkForwardOnly(home, app, dir, principal, currentActive, targetSHA string) error {
	if strings.TrimSpace(targetSHA) == "" {
		return nil
	}
	if currentActive != "" && targetSHA == currentActive {
		return nil
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("src: open %s: %w", dir, err)
	}
	h, err := historyAt(home, app, dir, principal)
	if err != nil {
		return err
	}
	var crossed []dbMigrationChange
	reachedTarget := false
	if h.Tip != "" {
		hash := plumbing.NewHash(h.Tip)
		for {
			c, err := r.CommitObject(hash)
			if err != nil {
				break
			}
			if commitTrailer(c.Message, "Principal") == "" {
				if c.Hash.String() == targetSHA {
					reachedTarget = true
				}
				break
			}
			rev := commitTrailer(c.Message, "Revision")
			if rev == "" {
				rev = commitTrailer(c.Message, "Request")
			}
			if rev == targetSHA || c.Hash.String() == targetSHA {
				reachedTarget = true
				break
			}
			if c.NumParents() > 0 {
				parent, perr := c.Parent(0)
				if perr != nil {
					return fmt.Errorf("src: read parent of %s: %w", shortSHA(c.Hash.String()), perr)
				}
				pTree, perr := parent.Tree()
				if perr != nil {
					return fmt.Errorf("src: read tree of %s: %w", shortSHA(parent.Hash.String()), perr)
				}
				cTree, cerr := c.Tree()
				if cerr != nil {
					return fmt.Errorf("src: read tree of %s: %w", shortSHA(c.Hash.String()), cerr)
				}
				diff, derr := verify.DiffMigrationTrees(pTree, cTree)
				if derr != nil {
					return fmt.Errorf("src: check database migrations: %w", derr)
				}
				if diff.Any() {
					crossed = append(crossed, dbMigrationChange{
						rev:   rev,
						req:   commitTrailer(c.Message, "Request"),
						files: diff.All(),
					})
				}
				hash = c.ParentHashes[0]
				if hash.String() == targetSHA {
					reachedTarget = true
					break
				}
				continue
			}
			break
		}
	}
	if len(crossed) > 0 {
		return formatDBForwardError(app, crossed)
	}
	if !reachedTarget {
		compareFrom := currentActive
		if compareFrom == "" {
			compareFrom = h.Tip
		}
		if compareFrom != "" && compareFrom != targetSHA {
			diff, derr := verify.DiffMigrations(dir, targetSHA, compareFrom)
			if derr != nil {
				return fmt.Errorf("src: check database migrations: %w", derr)
			}
			if diff.Any() {
				return formatDBForwardError(app, []dbMigrationChange{{
					rev:   compareFrom,
					files: diff.All(),
				}})
			}
		}
	}
	return nil
}

func checkForwardOnlyTrees(beforeTree, afterTree *object.Tree, rev, req, fix string) error {
	diff, err := verify.DiffMigrationTrees(beforeTree, afterTree)
	if err != nil {
		return fmt.Errorf("src: check database migrations: %w", err)
	}
	if !diff.Any() {
		return nil
	}
	return formatDBForwardErrorFix([]dbMigrationChange{{
		rev:   rev,
		req:   req,
		files: diff.All(),
	}}, fix)
}

func checkForwardOnlyDiff(dir, beforeSHA, afterSHA, rev, req, fix string) error {
	if beforeSHA == "" || afterSHA == "" || beforeSHA == afterSHA {
		return nil
	}
	diff, err := verify.DiffMigrations(dir, beforeSHA, afterSHA)
	if err != nil {
		return fmt.Errorf("src: check database migrations: %w", err)
	}
	if !diff.Any() {
		return nil
	}
	return formatDBForwardErrorFix([]dbMigrationChange{{
		rev:   rev,
		req:   req,
		files: diff.All(),
	}}, fix)
}

func formatDBForwardError(app string, crossed []dbMigrationChange) error {
	fix := "make a new change that repairs it forward"
	if strings.TrimSpace(app) != "" {
		fix = fmt.Sprintf("make a new change that repairs it forward (`bashy shape wish %s \"...\"`)", app)
	}
	return formatDBForwardErrorFix(crossed, fix)
}

func formatDBForwardErrorFix(crossed []dbMigrationChange, fix string) error {
	var parts []string
	for _, ch := range crossed {
		label := shortSHA(ch.rev)
		if ch.req != "" && ch.req != ch.rev {
			label += fmt.Sprintf(" (%q)", ch.req)
		}
		if len(ch.files) > 0 {
			label += ": " + strings.Join(ch.files, ", ")
		}
		parts = append(parts, label)
	}
	if strings.TrimSpace(fix) == "" {
		fix = "make a new change that repairs it forward"
	}
	return fmt.Errorf("src: restore refused: cannot undo or restore across database change %s; database changes go forward only — %s (%s)",
		strings.Join(parts, "; "), fix, verify.MigrationDetectionLimitation)
}
