package sdlc

import "testing"

// The repo's own PR lane config loads and validates as the lane reads it (b53c7ce9).
func TestRepoPRLaneConfig(t *testing.T) {
	cfg, err := LoadConfig("../../.bashy/sdlc.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePRConfig(cfg.PullRequests); err != nil {
		t.Fatal(err)
	}
	if cfg.Intake.Kind != IntakeKindPullRequest || cfg.Intake.Repository != "qiangli/yoke" {
		t.Fatalf("intake = %+v", cfg.Intake)
	}
}
