package standing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/social/card"
	"github.com/spf13/cobra"
)

// L1 is a single text exchange. Never accept a repository, grader command,
// or runnable workspace from the seat being measured.
var oneShotTask = regexp.MustCompile(`^l1/[a-z0-9][a-z0-9_-]*$`)

func BenchmarkCommand() *cobra.Command {
	var bench, seat, reader, vendor, model string
	var grade bool
	cmd := &cobra.Command{
		Use:   "benchmark PROFILE_JSON TASK",
		Short: "Challenge a card seat with a reader-selected agent-bench L1 task",
		Long: `Use profile show ID --json as PROFILE_JSON. Choose a task named by
that seat and a trusted local agent-bench checkout. Send the returned prompt
to the seat. Repeat with --grade --vendor V --model M and pipe the seat's
plain ANSWER.txt response to stdin. Send the reader-signed record to the
owner for countersigning. Compare scores (0 or 2) for the same artifact digest.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			task := args[1]
			if !oneShotTask.MatchString(task) {
				return errors.New("unsupported benchmark; select an l1/task text challenge")
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var view struct {
				Profile card.View `json:"profile"`
			}
			if err := json.Unmarshal(raw, &view); err != nil {
				return fmt.Errorf("benchmark profile: %w", err)
			}
			if err := card.ValidateCard(view.Profile.Card); err != nil {
				return err
			}
			if view.Profile.ID == "" || reader == view.Profile.ID {
				return errors.New("benchmark requires a resolved profile and a different reader owner")
			}
			offered := false
			for _, a := range view.Profile.Card.Agents {
				for _, s := range a.Skills {
					if a.Name == seat && s.Benchmark == task {
						offered = true
					}
				}
			}
			if !offered {
				return errors.New("benchmark not offered by this seat; choose a task named on its card")
			}

			root, err := os.OpenRoot(bench)
			if err != nil {
				return err
			}
			defer root.Close()
			prompt, err := root.ReadFile("packs/" + task + "/fixture/TASK.md")
			if err != nil {
				return err
			}
			grader, err := root.ReadFile("packs/l1/grader/grade.py")
			if err != nil {
				return err
			}
			key, err := root.ReadFile("packs/l1/grader/answers.json")
			if err != nil {
				return err
			}
			digest := sha256.New()
			for _, data := range [][]byte{prompt, grader, key} {
				fmt.Fprintf(digest, "%d:", len(data))
				digest.Write(data)
			}
			artifact := fmt.Sprintf("%s@sha256:%x", task, digest.Sum(nil))
			out := json.NewEncoder(cmd.OutOrStdout())
			if !grade {
				return out.Encode(map[string]string{"artifact": artifact, "prompt": string(prompt)})
			}
			r := Record{Work: Work{ID: rand.Text(), Owner: view.Profile.ID, Seat: seat, Peer: reader,
				Vendor: vendor, Model: model, Source: "benchmark", Artifact: artifact}}
			if err := r.Validate(); err != nil {
				return err
			}
			r.Work.Score, err = gradeAnswer(cmd.Context(), task, grader, key, cmd.InOrStdin())
			if err != nil {
				return err
			}
			device, err := feed.LoadOrCreateKey(feed.KeyDir())
			if err != nil {
				return err
			}
			if err := r.Sign(reader, device); err != nil {
				return err
			}
			return out.Encode(r)
		},
	}
	cmd.Flags().StringVar(&bench, "bench", "", "reader's trusted agent-bench checkout")
	cmd.Flags().StringVar(&seat, "seat", "", "exact role on the card")
	cmd.Flags().StringVar(&reader, "reader", "", "reader owner ID")
	cmd.Flags().BoolVar(&grade, "grade", false, "grade the answer from stdin and sign the result")
	cmd.Flags().StringVar(&vendor, "vendor", "", "observed vendor of the measured seat")
	cmd.Flags().StringVar(&model, "model", "", "observed model of the measured seat")
	for _, f := range []string{"bench", "seat", "reader"} {
		_ = cmd.MarkFlagRequired(f)
	}
	return cmd
}

func gradeAnswer(ctx context.Context, task string, grader, key []byte, in io.Reader) (float64, error) {
	answer, err := io.ReadAll(io.LimitReader(in, 4097))
	if err != nil || len(answer) == 0 || len(answer) > 4096 {
		return 0, errors.New("expected a single L1 answer on stdin (1 to 4096 bytes)")
	}
	dir, err := os.MkdirTemp("", "standing-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	// Run a snapshot of the reader's shared grader, independent of all
	// per-task scripts. Only ANSWER.txt contains peer data.
	for name, data := range map[string][]byte{"grade.py": grader, "answers.json": key, "ANSWER.txt": answer} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return 0, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, "python3", "-I", "-S", "grade.py", ".", task+"/fixture")
	run.Dir = dir
	raw, err := run.Output()
	if err != nil {
		return 0, fmt.Errorf("L1 grader unavailable; check python3 and the reader's checkout: %w", err)
	}
	var result struct {
		Points *int
		Fail   *bool
	}
	if json.Unmarshal(raw, &result) != nil || result.Points == nil || result.Fail == nil ||
		(*result.Points != 0 && *result.Points != 2) || *result.Fail != (*result.Points == 0) {
		return 0, errors.New("invalid L1 grade; restore the trusted agent-bench checkout")
	}
	return float64(*result.Points), nil
}
