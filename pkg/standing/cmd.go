package standing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/qiangli/yoke/pkg/feed"
	"github.com/spf13/cobra"
)

func readJSON(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return fmt.Errorf("standing: %s: %w; supply one JSON object", path, err)
	}
	if d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("standing: trailing content in %s; supply one JSON object", path)
	}
	return nil
}

// NewCmd exposes the same local records to agents and the summary skill.
// Signatures are exchanged as files. Sign never overwrites its input.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "standing", Short: "Sign and verify measured work for an owner's seat", SilenceUsage: true}
	cmd.PersistentFlags().Bool("json", false, "emit machine-readable JSON (default)")
	var as, owner, seat, knownFile string
	sign := &cobra.Command{
		Use: "sign RECORD", Short: "Countersign the evaluator's record with the seat owner's feed key and print JSON", Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			var r Record
			if err := readJSON(args[0], &r); err != nil {
				return err
			}
			if err := r.check(); err != nil {
				return err
			}
			if len(r.Signatures) != 1 {
				return errors.New("standing: need one evaluator signature; use the output of standing review or benchmark")
			}
			if as != r.Work.Owner {
				return errors.New("standing: only the seat owner may countersign; specify --as with that owner")
			}
			key, err := feed.LoadOrCreateKey(feed.KeyDir())
			if err != nil {
				return err
			}
			if err := r.Sign(as, key); err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(r)
		},
	}
	sign.Flags().StringVar(&as, "as", "", "seat owner countersigning this record")
	verify := &cobra.Command{
		Use: "verify RECORD...", Short: "Check both signatures and return unique records for one owner's seat", Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			var known map[string]string
			if knownFile != "" {
				if err := readJSON(knownFile, &known); err != nil {
					return err
				}
				if known == nil {
					return errors.New("standing: expected an owner to feed public key JSON map for --known")
				}
			}
			var result selection
			records := make([]Record, 0, len(args))
			for _, path := range args {
				var r Record
				if err := readJSON(path, &r); err != nil {
					var fileErr *os.PathError
					if errors.As(err, &fileErr) {
						return err
					}
					result.skip("invalid record JSON")
					continue
				}
				records = append(records, r)
			}
			out, err := result.selectRecords(records, owner, seat, known)
			if err != nil {
				return err
			}
			result.Records = out
			return json.NewEncoder(c.OutOrStdout()).Encode(result)
		},
	}
	verify.Flags().StringVar(&owner, "owner", "", "owner of the seat")
	verify.Flags().StringVar(&seat, "seat", "", "seat name, independent of model")
	verify.Flags().StringVar(&knownFile, "known", "", "reader's JSON map of owner IDs to trusted base64 feed public keys")
	cmd.AddCommand(ReviewCommand(), BenchmarkCommand(), sign, verify)
	return cmd
}
