package agentpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

func newLeaseCommand(open func(context.Context) (*Pool, error)) *cobra.Command {
	var member, band, role, repo, vendor, task string
	var limit time.Duration
	var today bool
	cmd := &cobra.Command{
		Use:   "lease (--member NAME | --band L1-L5) --role worker|manager",
		Short: "Lease one live agent session, by member or by band",
		Long: `Ask the dispatcher for a live session. --member takes a name, nick or id from
bashy agent roster; --band takes any enabled binding at that band or above.
Message the session with bashy mb send SESSION. The lease token is written to a
private file, never to a command line; end the lease with
bashy fleet pool release --lease-file FILE.`,
		Example: `  bashy fleet pool lease --member Bob --role worker --json
  bashy fleet pool lease --band L4 --role manager --vendor codex`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (member == "") == (band == "") {
				return errors.New("name one of --member NAME or --band L1-L5; list members with bashy agent roster")
			}
			if role != "worker" && role != "manager" {
				return errors.New("--role must be worker or manager")
			}
			if member != "" && vendor != "" {
				return errors.New("--vendor goes with --band; a member already has its tool")
			}
			if limit <= 0 || limit > 24*time.Hour {
				return errors.New("--for must be more than 0 and at most 24h")
			}
			r := Request{For: limit, Member: member, Role: role, Vendor: vendor, Repo: repo, Task: cleanTask(task)}
			if band != "" {
				level, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(band), "L"))
				if err != nil || level < 1 || level > 5 {
					return fmt.Errorf("invalid band %q; use --band L4", band)
				}
				r.Band = level
			}
			if r.Repo == "" {
				dir, err := os.Getwd()
				if err != nil {
					return err
				}
				r.Repo = dir
			}
			ctx := WithYoloFlag(cmd)
			p, err := open(ctx)
			if err != nil {
				return err
			}
			if err := p.mayLease(role); err != nil {
				return err
			}
			var s Session
			if today {
				caller, proof := bus.ProveCaller()
				if proof != nil || !caller.Person {
					return errors.New("Today sessions require the owner. Sign in with bashy app")
				}
				s, err = p.LeaseForOwner(ctx, r, Yolo(ctx))
			} else {
				s, err = p.Lease(ctx, r)
			}
			if err != nil {
				return err
			}
			file := p.leaseFile(s.ID)
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err == nil {
				err = os.WriteFile(file, []byte(s.Lease+"\n"), 0o600)
			}
			if err != nil {
				return errors.Join(fmt.Errorf("keep the lease of %s: %w", s.ID, err), p.Release(context.WithoutCancel(ctx), s.Lease))
			}
			out := cmd.OutOrStdout()
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				return json.NewEncoder(out).Encode(struct {
					Session
					LeaseFile string `json:"lease_file"`
				}{s, file})
			}
			name := s.Agent.Name
			if s.Agent.Nick != "" {
				name = s.Agent.Nick + " (" + name + ")"
			}
			fmt.Fprintf(out, "%s leased as %s, session %s\nmessage: bashy mb send %s TEXT\nend:     bashy fleet pool release --lease-file %q\n", name, role, s.ID, s.ID, file)
			return nil
		},
	}
	cmd.Flags().BoolVar(&today, "today", false, "start for Today chat as the owner, with --member and --task")
	cmd.Flags().StringVar(&member, "member", "", "member name, nick or id")
	cmd.Flags().StringVar(&band, "band", "", "lowest acceptable band, L1 to L5")
	cmd.Flags().StringVar(&role, "role", "worker", "worker or manager")
	cmd.Flags().DurationVar(&limit, "for", 8*time.Hour, "time limit; the lease also ends when the session that asked for it ends")
	cmd.Flags().StringVar(&repo, "repo", "", "repository the work is in (default: current directory)")
	cmd.Flags().StringVar(&vendor, "vendor", "", "with --band, the required tool or provider")
	cmd.Flags().StringVar(&task, "task", "", "one short line describing what the member is working on")
	cmd.Flags().Bool("yolo", false, "trust the launch folder and allow unattended tool approvals for this session")
	return cmd
}

func newReleaseCommand(open func(context.Context) (*Pool, error)) *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "release --lease-file FILE",
		Short: "End a lease and stop its session",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errors.New("a lease token never goes on the command line; use --lease-file FILE, or --lease-file - to read it from stdin")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return errors.New("--lease-file is required; bashy fleet pool lease prints the file")
			}
			in := cmd.InOrStdin()
			if file != "-" {
				f, err := os.Open(file)
				if errors.Is(err, os.ErrNotExist) {
					return fmt.Errorf("no lease file %s; the lease may have ended already. See bashy fleet pool status", file)
				} else if err != nil {
					return err
				}
				defer f.Close()
				in = f
			}
			data, err := io.ReadAll(io.LimitReader(in, 1<<10))
			if err != nil {
				return err
			}
			lease := strings.TrimSpace(string(data))
			p, err := open(cmd.Context())
			if err != nil {
				return err
			}
			sessions, err := p.Sessions()
			if err != nil {
				return err
			}
			i := slices.IndexFunc(sessions, func(x Session) bool { return x.Lease != "" && x.Lease == lease })
			if i < 0 {
				return errors.New("no session holds that lease; it may have ended already. See bashy fleet pool status")
			}
			if err := p.Release(cmd.Context(), lease); err != nil {
				return err
			}
			if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"released": sessions[i].ID})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "released %s\n", sessions[i].ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "lease-file", "", "file holding the lease token, or - for stdin")
	return cmd
}

func (p *Pool) leaseFile(session string) string {
	return filepath.Join(p.Dir, "leases", session)
}
