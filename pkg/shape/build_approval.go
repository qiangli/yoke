package shape

import (
	"path/filepath"

	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

const (
	buildUnrecorded = "This change adds a build command and no verification record of it names that command, so Approve is not offered. Verify it first."
	buildUnread     = "Whether this change adds a build command cannot be read, so Approve is not offered."
)

// BuildApproval is what a surface that offers Approve says about a first build
// script: line is the recorded command, to show beside Approve; blocked is why
// there is no Approve. Both are "" for a change that adds none.
func (s Service) BuildApproval(c Candidate) (line, blocked string) {
	// Only a web app's candidate is built from package.json.
	if s.isBashy() || s.Kind() != "web" || s.ProfilePage() != nil || c.Kind == KindRequest || c.Rev == "" {
		return "", ""
	}
	recorded := ""
	if c.Verdict != nil {
		recorded = c.Verdict.BuildAdded
	}
	switch c.Status {
	case Approved:
		return shapeverify.BuildLine(recorded), ""
	case Ready, Verified:
	default:
		return "", ""
	}
	dir, err := s.CandidateDir(s.candidateQueuePrincipal(c), c.ID)
	if err != nil {
		return "", buildUnread
	}
	added, err := shapeverify.AddedBuild(filepath.Join(dir, "work"), c.BaseRev, c.Rev)
	switch {
	case err != nil:
		return "", buildUnread
	case added == "":
		return "", ""
	case added != recorded:
		return "", buildUnrecorded
	}
	return shapeverify.BuildLine(added), ""
}

// WithBuildApproval fills c's BuildLine and ApproveBlocked.
func (s Service) WithBuildApproval(c Candidate) Candidate {
	c.BuildLine, c.ApproveBlocked = s.BuildApproval(c)
	return c
}

// buildNote is BuildApproval as a sentence to add to a notice, or "".
func (s Service) buildNote(c Candidate) string {
	line, blocked := s.BuildApproval(c)
	if note := line + blocked; note != "" {
		return " " + note
	}
	return ""
}
