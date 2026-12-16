package otelquery

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Marks is the delivery-versus-growth record a steward reads before it
// starts more work (S914 W1). Counts come from the sprint board's events;
// when the window holds none, from the board files, and Source says so.
type Marks struct {
	Schema        string    `json:"schema_version"`
	Window        string    `json:"window"`
	WindowMS      int64     `json:"window_ms"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	Delivered     int       `json:"delivered"`
	Opened        int       `json:"opened"`
	Closed        int       `json:"closed"`
	OpenInSprints int       `json:"open_in_sprints"`
	OpenSprints   int       `json:"open_sprints"`
	ClosedPerDay  float64   `json:"closed_per_day"`
	// Superseded counts sprints superseded in the window, apart from delivery.
	Superseded int `json:"superseded"`
	// OldestSubmitted is the story waiting longest for acceptance.
	OldestSubmitted      string `json:"oldest_submitted,omitempty"`
	OldestSubmittedAgeMS int64  `json:"oldest_submitted_age_ms"`
	Source               string `json:"source"`
	Message              string `json:"message,omitempty"`
}

const (
	MarksSchema     = "bashy-marks-v1"
	MarksFromEvents = "board events"
	MarksFromFiles  = "board files"
)

// BoardMarks is installed by weave, which owns the board format.
var BoardMarks func(from, now time.Time) (Marks, error)

// ParseWindow reads 1d, 7d or any Go duration.
func ParseWindow(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d, nil
	}
	return 0, fmt.Errorf("--window %q is not a window; use 1d, 7d or a duration such as 12h: bashy otel query marks --window 1d", s)
}

// ReadMarks fills the window fields around the board reader.
func ReadMarks(window string, now time.Time) (Marks, error) {
	d, err := ParseWindow(window)
	if err != nil {
		return Marks{}, err
	}
	m, err := ReadMarksFor(d, now)
	m.Window = window
	return m, err
}

// ReadMarksFor reads the marks over a window given as a duration.
func ReadMarksFor(d time.Duration, now time.Time) (Marks, error) {
	if BoardMarks == nil {
		return Marks{}, fmt.Errorf("marks: no board reader is linked in this binary; run it as bashy otel query marks")
	}
	m, err := BoardMarks(now.Add(-d), now)
	if err != nil {
		return Marks{}, err
	}
	m.Schema, m.Window, m.WindowMS, m.From, m.To = MarksSchema, d.String(), d.Milliseconds(), now.Add(-d), now
	m.ClosedPerDay = float64(m.Closed) / d.Hours() * 24
	return m, nil
}

func marksCmd(opts *Options) *cobra.Command {
	window := "1d"
	cmd := &cobra.Command{
		Use:   "marks",
		Short: "Delivered, opened and closed work, open sprints and the oldest submitted story",
		Long: "Count, over the window, the feature stories accepted (accepting is merging), the work opened and closed, " +
			"the stories open in open sprints, the open sprints, closed per day and the age of the oldest submitted story. " +
			"Read from the sprint board's events; with none in the window, from the board files, as the source field says.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, err := ReadMarks(window, time.Now())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if opts.JSON {
				return json.NewEncoder(out).Encode(m)
			}
			fmt.Fprintf(out, "window %s (source: %s)\n", m.Window, m.Source)
			if m.Message != "" {
				fmt.Fprintln(out, m.Message)
			}
			fmt.Fprintf(out, "delivered %d  opened %d  closed %d  closed/day %.1f\n", m.Delivered, m.Opened, m.Closed, m.ClosedPerDay)
			fmt.Fprintf(out, "open in sprints %d  open sprints %d  superseded %d\n", m.OpenInSprints, m.OpenSprints, m.Superseded)
			if m.OldestSubmitted != "" {
				fmt.Fprintf(out, "oldest submitted %s, %s\n", m.OldestSubmitted, time.Duration(m.OldestSubmittedAgeMS)*time.Millisecond)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&window, "window", window, "measurement window: 1d, 7d or a duration")
	return cmd
}
