package boardwait

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/cobra"
)

func TestWaitBetweenPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetOut(&out)
		start := time.Now()
		o := Options{Event: "done", timeout: 100 * time.Millisecond}
		err := o.Run(cmd, func(since time.Time) (any, string, string, error) {
			if !since.Equal(start) {
				t.Fatal("start boundary moved")
			}
			if time.Since(start) >= 50*time.Millisecond {
				return "done", "done", "", nil
			}
			return nil, "", "doing", nil
		})
		if err != nil || out.String() != "done\n" {
			t.Fatal(out.String(), err)
		}
	})
}
