// Package registered adapts fleet command records to the shell interpreter.
package registered

import (
	"context"
	"fmt"
	"os/exec"
	"slices"

	"github.com/qiangli/bash/expand"
	"github.com/qiangli/bash/interp"
	"github.com/qiangli/yoke/pkg/core/atlas"
	"github.com/qiangli/yoke/pkg/core/fleet"
)

// Commands joins the registered command lookup and interpreter rung. The
// host supplies its catalog, executable path and optional argv adaptation.
type Commands struct {
	Find          func(string) (fleet.Command, bool)
	Installer     fleet.CommandInstaller
	SelfPath      func() string
	ShapeArgv     func(string, []string) ([]string, error)
	Certification func() bool
}

// Lookup resolves a name or alias in the current registered ring.
func (c Commands) Lookup(name string) (fleet.Command, bool) {
	if name == "" || c.Find == nil || c.certifying() {
		return fleet.Command{}, false
	}
	return c.Find(name)
}

func (c Commands) certifying() bool { return c.Certification != nil && c.Certification() }

// Argv resolves a record to the argv that runs it: a download
// record is provisioned first (cache-first; the record's digest is the trust
// root), an exec record splices the user args, a script body re-enters bashy.
func (c Commands) Argv(ctx context.Context, rec fleet.Command, args []string) ([]string, error) {
	// --help never runs the record, on any door (Command.HelpArgv).
	if argv := rec.HelpArgv(c.SelfPath(), args); argv != nil {
		return argv, nil
	}
	bin := ""
	if rec.Mode() == atlas.RegisteredDownload {
		if c.Installer == nil {
			return nil, fmt.Errorf("fleet: command %q: download installer is unavailable", rec.Name)
		}
		p, err := c.Installer.InstallCommand(ctx, rec)
		if err != nil {
			return nil, err
		}
		bin = p
	}
	argv := rec.Argv(c.SelfPath(), bin, args)
	if len(argv) == 0 {
		return nil, fmt.Errorf("registered command %q has no runnable implementation", rec.Name)
	}
	if c.ShapeArgv != nil {
		return c.ShapeArgv(rec.Name, argv)
	}
	return argv, nil
}

// Resolve is the ring's answer to the shell's OWN introspection —
// `type`, `command -v`, `command -V` — wired through interp.CommandResolver
// on both wireExec branches. Dispatch alone is not enough: a registered name
// RAN while `command -v NAME` said not found, so a script that probes before
// calling (the idiom every portable script uses) concluded the command was
// absent. The resolver reports the name exactly where the exec rung sits —
// after the shell's own names, before PATH — and stands down with
// registeredLookup under VSC_PROFILE=cert.
//
// Path is deliberately empty for every mode, so `command -v NAME` prints the
// bare NAME (the builtin/function shape): an exec record's argv[0] may carry
// baked arguments (`git log --oneline`) that `$(command -v gl)` would lose,
// and a download record's binary may not be provisioned yet. `type -t` says
// `file` — of bash's closed vocabulary, the one a script switching on it
// expects for something the shell hands off rather than runs itself.
//
// Schema is the record's persisted `args:` (fleet.Command.Args) projected
// field for field onto interp.CommandSchema (registeredSchema). The runner
// binds and validates an invocation against it BEFORE the exec rung sees
// the argv, so a script body is never entered on bad input; bashy only
// copies — yoke owns the record and sh owns the ONE binder. A record
// without `args:` hands over a nil Schema: the pre-schema pass-through, argv
// untouched.
func (c Commands) Resolve(name string) (interp.ResolvedCommand, bool) {
	rec, ok := c.Lookup(name)
	if !ok {
		return interp.ResolvedCommand{}, false
	}
	desc := fmt.Sprintf("%s is a bashy registered command (%s)", name, rec.Mode())
	if name != rec.Name {
		desc = fmt.Sprintf("%s is a bashy registered command (%s, alias of %s)", name, rec.Mode(), rec.Name)
	}
	return interp.ResolvedCommand{Desc: desc, Schema: Schema(rec.Args)}, true
}

// Schema is the plain copy from the persisted record type to the
// interpreter's: the two are declared field for field (yoke
// pkg/fleet/command_schema.go mirrors sh interp/api.go) precisely so this
// adapter carries no rule of its own. nil in, nil out — an absent `args:`
// must stay absent, not become an empty schema that accepts no arguments.
func Schema(args *fleet.CommandSchema) *interp.CommandSchema {
	if args == nil {
		return nil
	}
	schema := &interp.CommandSchema{}
	if len(args.Positionals) > 0 {
		schema.Positionals = make([]interp.CommandParameter, len(args.Positionals))
		for i, p := range args.Positionals {
			schema.Positionals[i] = interp.CommandParameter{
				Name:     p.Name,
				Type:     p.Type,
				Required: p.Required,
				Default:  p.Default,
				Enum:     slices.Clone(p.Enum),
			}
		}
	}
	if len(args.Flags) > 0 {
		schema.Flags = make([]interp.CommandFlag, len(args.Flags))
		for i, f := range args.Flags {
			schema.Flags[i] = interp.CommandFlag{
				Name:      f.Name,
				Shorthand: f.Shorthand,
				Type:      f.Type,
				Required:  f.Required,
				Default:   f.Default,
				Enum:      slices.Clone(f.Enum),
			}
		}
	}
	return schema
}

// Handler is the innermost ExecHandler rung. It sits AFTER the
// coreutils applet handler on both wireExec branches, so an applet always
// wins and every middleware outside it has already seen the registered
// name. A miss falls through to the interpreter's PATH exec unchanged.
func (c Commands) Handler() func(interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			if len(args) == 0 {
				return next(ctx, args)
			}
			rec, ok := c.Lookup(args[0])
			if !ok {
				return next(ctx, args)
			}
			hc := interp.HandlerCtx(ctx)
			argv, err := c.Argv(ctx, rec, args[1:])
			if err != nil {
				fmt.Fprintf(hc.Stderr, "bashy: %s: %v\n", args[0], err)
				return interp.ExitStatus(126)
			}
			if len(rec.Env) == 0 && rec.Cwd == "" {
				// The interpreter's own exec runs argv[0] (now an absolute path,
				// a PATH name, or bashy itself) with the handler's dir/env/stdio.
				return next(ctx, argv)
			}
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir = hc.Dir
			if rec.Cwd != "" {
				cmd.Dir = rec.Cwd
			}
			cmd.Env = interp.NativeExecEnv(append(HandlerEnv(hc.Env), rec.Env...), argv[0])
			cmd.Stdin, cmd.Stdout, cmd.Stderr = hc.Stdin, hc.Stdout, hc.Stderr
			if err := cmd.Run(); err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					return interp.ExitStatus(uint8(ee.ExitCode()))
				}
				fmt.Fprintf(hc.Stderr, "bashy: %s: %v\n", args[0], err)
				return interp.ExitStatus(126)
			}
			return nil
		}
	}
}

// HandlerEnv flattens the interpreter environment to KEY=VALUE, the shape a
// spawned process observes (set variables only).
func HandlerEnv(env expand.Environ) []string {
	if env == nil {
		return nil
	}
	var out []string
	env.Each(func(name string, vr expand.Variable) bool {
		if vr.IsSet() {
			out = append(out, name+"="+vr.String())
		}
		return true
	})
	return out
}

// Resolver composes the resolver wireExec hands the interpreter:
// the registered ring's, widened so `type make` / `command -v make` name
// what actually runs — the in-process coreutils applet (plus, off the
// POSIX branch, this fallthrough) — instead of whatever make the host PATH
// happens to hold. Path stays empty on purpose: `command -v` then prints
// the bare name, which re-resolves to the applet, and `type -p` honestly
// prints nothing (there is no make file). Schema stays nil, so the exec
// ladder is untouched. Certification runs stand down entirely.
func (c Commands) Resolver(posix bool) interp.CommandResolverFunc {
	return func(name string) (interp.ResolvedCommand, bool) {
		if name == "make" && !c.certifying() {
			desc := "make is a bashy in-process applet (coreutils POSIX make"
			if !posix {
				desc += "; with no makefile in the directory it forwards to bashy dag"
			}
			desc += ")"
			return interp.ResolvedCommand{Desc: desc}, true
		}
		return c.Resolve(name)
	}
}
