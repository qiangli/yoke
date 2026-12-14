// Package boardwait shares the time boundary and output contract of board waits.
package boardwait

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var ErrTimeout = errors.New("timeout waiting")

type Options struct {
	Event   string
	since   string
	timeout time.Duration
	json    bool
}

func (o Options) JSON() bool { return o.json }

func (o *Options) Flags(cmd *cobra.Command, events string) {
	f := cmd.Flags()
	f.StringVar(&o.Event, "for", "", "event to wait for ("+events+")")
	f.StringVar(&o.since, "since", "", "look back to an RFC3339 timestamp or by a duration (default: from now)")
	f.DurationVar(&o.timeout, "timeout", 5*time.Minute, "maximum wait")
	f.BoolVar(&o.json, "json", false, "print the matching record or timeout state as JSON")
}

// Run takes one snapshot per poll. A time boundary fixed before the first
// read includes events arriving during that read, even on a busy board.
func (o Options) Run(cmd *cobra.Command, read func(time.Time) (record any, line, state string, err error)) error {
	since := time.Now()
	if o.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	if o.since != "" {
		if d, err := time.ParseDuration(o.since); err == nil && d >= 0 {
			since = since.Add(-d)
		} else {
			t, err := time.Parse(time.RFC3339Nano, o.since)
			if err != nil {
				return errors.New("--since needs an RFC3339 timestamp or a duration such as 5m")
			}
			since = t
		}
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), o.timeout)
	defer cancel()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	final := false
	for {
		record, line, state, err := read(since)
		if err != nil {
			return err
		}
		if record != nil {
			if o.json {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(record)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.TrimSpace(line))
			return err
		}
		if final {
			if o.json {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"timeout": true, "for": o.Event, "state": state}); err != nil {
					return err
				}
			}
			return fmt.Errorf("%w for %s; last state: %s", ErrTimeout, o.Event, state)
		}
		select {
		case <-ctx.Done():
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			// Recheck for changes between the last poll and a short deadline.
			final = true
		case <-tick.C:
		}
	}
}
