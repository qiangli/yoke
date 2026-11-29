package fleet

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/assetring"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func appRecord() *recordSpec {
	return newRecordSpec(typedRecord[App]{
		Get:  withCatalogGet((*Catalog).App),
		Name: func(a *App) *string { return &a.Name },
		Ring: func(a App) assetring.Ring { return a.Ring },
		Parse: func(fallback string, body []byte) ([]App, error) {
			a, err := ParseApp(fallback, body, nil)
			if err != nil {
				return nil, err
			}
			return []App{a}, nil
		},
		Save:      withCatalogSave((*Catalog).SaveApp),
		Check:     withCatalogSave((*Catalog).checkApp),
		ShowShort: "Print a registered app's record",
		AddDoc: verbDoc{
			Use:     "add (<name> (--port N | --type site --source DIR) [flags] | <file>|-)",
			Aliases: []string{"register"},
			Short:   "Register a local web app as a console tile",
			Long: "Register a local web server as an Apps tile, proxied at /<name>/ to\n" +
				"127.0.0.1:<port>, or link a live static directory with --type site.\n" +
				"The record is read as data: the console never runs\n" +
				"anything to discover a registered app. A name the console already uses\n" +
				"(a builtin panel, an atlas surface, a reserved mount) is refused.\n\n" +
				AppsHint + ".",
			Example: "  bashy app add jupyter --port 8888 --label Jupyter --icon 📓 --start jupyter --start lab\n" +
				"  bashy app add vlog --type site --source /absolute/path/to/vlog\n" +
				"  bashy app add ./grafana.yaml",
		},
		SetDoc: verbDoc{
			Short: "Modify a registered app",
			Long:  "Modify a registered app. An entry from a shared ring gains a sparse local overlay.",
		},
		ForceDoc: "take a name that already belongs to another registered app",
		Flags: []kindFlag{
			intFlag("port", "port", "loopback port the app listens on", "loopback port the app listens on", func(a *App) *int { return &a.Port }),
			strFlag("label", "label", "tile label (default: the name)", "tile label (default: the name)", func(a *App) *string { return &a.Label }),
			strFlag("icon", "icon", "one emoji, or SVG path data on a 24 grid", "one emoji, or SVG path data on a 24 grid", func(a *App) *string { return &a.Icon }),
			strFlag("tip", "tip", "tile tooltip", "tile tooltip", func(a *App) *string { return &a.Tip }),
			listFlag("start", "start", "start-hint argv element shown when the app is down (repeatable; never run)", "start-hint argv element shown when the app is down (repeatable; never run)",
				func(a *App, argv []string) error { a.Start = argv; return nil }),
			strFlag("auth", "auth", "auth tier: system (default), public or custom", "auth tier: system (default), public or custom", func(a *App) *string { return &a.Auth }),
			strFlag("type", "type", "app type: proxy (default), shaped or site", "app type: proxy (default), shaped or site", func(a *App) *string { return &a.Type }),
			strFlag("source", "source", "shaped/site source; site links an absolute live directory", "shaped/site source; site links an absolute live directory", func(a *App) *string { return &a.Source }),
			strFlag("login-path", "login_path", "custom auth only: app-relative login path", "custom auth only: app-relative login path", func(a *App) *string { return &a.LoginPath }),
		},
		Saved: withCommandSaved(func(cmd *cobra.Command, _ *Catalog, a App, set bool) error {
			if set {
				fmt.Fprintln(cmd.OutOrStdout(), a.Name)
			} else if a.IsShaped() {
				fmt.Fprintf(cmd.OutOrStdout(), "%s -> /%s/ (shaped, %s)\n", a.Name, a.Name, a.Source)
			} else if a.IsSite() {
				fmt.Fprintf(cmd.OutOrStdout(), "%s -> /%s/ (site, %s)\n", a.Name, a.Name, a.Source)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "%s -> /%s/ (127.0.0.1:%d)\n", a.Name, a.Name, a.Port)
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "note: "+AppsHint)
			return nil
		}),
	})
}

func personRecord() *recordSpec {
	return newRecordSpec(typedRecord[Person]{
		Get:     withCatalogGet((*Catalog).Person),
		Name:    func(p *Person) *string { return &p.Handle },
		Ring:    func(p Person) assetring.Ring { return p.Ring },
		Aliases: func(p *Person) *[]string { return &p.Aliases },
		Parse: func(fallback string, body []byte) ([]Person, error) {
			p, err := ParsePerson(fallback, body, nil)
			if err != nil {
				return nil, err
			}
			return []Person{p}, nil
		},
		Save: withCatalogSave((*Catalog).SavePerson),
		// Adding is not replacing: a handle that already names someone is
		// refused unless --force says so.
		BeforeAdd: withCommandCatalog(func(cmd *cobra.Command, c *Catalog, p Person) error {
			if force, _ := cmd.Flags().GetBool("force"); force {
				return nil
			}
			return c.refuseExistingPerson(p.Handle)
		}),
		ShowShort: "Print a person's record",
		AddDoc: verbDoc{
			Use:   "add (<handle> [flags] | <file>|-)",
			Short: "Add a human principal",
			Long: "Add a human principal.\n\n" +
				"Account names are recorded per host, never globally. Assuming the local\n" +
				"$USER exists on a remote machine is the most common way a cross-host\n" +
				"reach fails, so an unbound host makes `whois` say it is guessing.",
			Example: "  bashy person add alice --display \"Alice\" --email alice@example.com --os-user host-a=alice --os-user host-b=al",
		},
		SetDoc:   verbDoc{Short: "Modify a human principal"},
		ForceDoc: "replace an existing person, or take a name that already belongs to someone else",
		AliasDoc: aliasDoc{Add: "an additional name (repeatable)", AddAlias: "add a name (repeatable)", RmAlias: "drop a name (repeatable)"},
		Flags: []kindFlag{
			strFlag("display", "display", helpDisplay, helpDisplay, func(p *Person) *string { return &p.Display }),
			strFlag("email", "email", "account email; authoritative identity when paired", "account email", func(p *Person) *string { return &p.Email }),
			strFlag("default-os-user", "default_os_user", "account name on hosts with no explicit binding", "account name on hosts with no explicit binding", func(p *Person) *string { return &p.DefaultOSUser }),
			listFlag("os-user", "os_users", "host=account binding (repeatable)", "host=account binding (repeatable)", applyOSUsers),
			listFlag("host", "hosts", "a host this person owns (repeatable)", "",
				func(p *Person, hosts []string) error { p.Hosts = mergeAliases(p.Hosts, hosts, nil); return nil }),
		},
		Saved: withCommandSaved(func(cmd *cobra.Command, _ *Catalog, p Person, _ bool) error {
			fmt.Fprintln(cmd.OutOrStdout(), p.Handle)
			return nil
		}),
	})
}

// applyOSUsers merges repeatable host=account bindings into a person's
// per-host account map.
func applyOSUsers(p *Person, bindings []string) error {
	for _, b := range bindings {
		host, user, ok := strings.Cut(b, "=")
		if !ok || host == "" || user == "" {
			return fmt.Errorf("fleet: --os-user wants host=account, got %q", b)
		}
		if p.OSUsers == nil {
			p.OSUsers = map[string]string{}
		}
		p.OSUsers[host] = user
	}
	return nil
}

func hostRecord() *recordSpec {
	return newRecordSpec(typedRecord[Host]{
		Get:     withCatalogGet((*Catalog).Host),
		Name:    func(h *Host) *string { return &h.Name },
		Ring:    func(h Host) assetring.Ring { return h.Ring },
		Aliases: func(h *Host) *[]string { return &h.Aliases },
		Parse: func(fallback string, body []byte) ([]Host, error) {
			h, err := ParseHost(fallback, body, nil)
			if err != nil {
				return nil, err
			}
			return []Host{h}, nil
		},
		Save:      withCatalogSave((*Catalog).SaveHost),
		ShowShort: "Print a host's reach record",
		AddDoc: verbDoc{
			Use:   "add (<name> [flags] | <file>|-)",
			Short: "Add a static reach alias for a machine",
			Long: "Add a static reach alias for a machine.\n\n" +
				"A host entry carries only what discovery cannot: the address on a network\n" +
				"with no mDNS, a non-default ssh port, the account name to use there.",
			Example: "  bashy host add lab --address lab.example.test --ssh-user me --ssh-port 2222",
		},
		SetDoc:   verbDoc{Short: "Modify a host's reach record"},
		AliasDoc: aliasDoc{Add: "an additional name (repeatable)", AddAlias: "add a name (repeatable)", RmAlias: "drop a name (repeatable)"},
		NameFlag: "store under this name instead of the document's own",
		Flags: []kindFlag{
			strFlag("display", "display", helpDisplay, helpDisplay, func(h *Host) *string { return &h.Display }),
			strFlag("address", "address", "where the machine answers: a DNS name or address literal", "where the machine answers: a DNS name or address literal", func(h *Host) *string { return &h.Address }),
			strFlag("ssh-user", "ssh_user", "account name on this host", "account name on this host", func(h *Host) *string { return &h.SSHUser }),
			intFlag("ssh-port", "ssh_port", "non-default ssh port", "non-default ssh port", func(h *Host) *int { return &h.SSHPort }),
			strFlag("lan-endpoint", "lan_endpoint", "service URL reachable only from the same network", "service URL reachable only from the same network", func(h *Host) *string { return &h.LANEndpoint }),
			strFlag("notes", "notes", "free-form notes", "free-form notes", func(h *Host) *string { return &h.Notes }),
		},
		Saved: withCommandSaved(func(cmd *cobra.Command, _ *Catalog, h Host, _ bool) error {
			fmt.Fprintln(cmd.OutOrStdout(), h.Name)
			return nil
		}),
	})
}

func toolRecord() *recordSpec    { return corefleet.ToolRecord() }
func commandRecord() *recordSpec { return corefleet.CommandRecord() }

func modelRecord() *recordSpec {
	return corefleet.ModelRecord(ParseModel, func(c *corefleet.Catalog, model Model) string {
		check := catalogOwner(c).VerifyModel(model.Name, Probes(nil))
		if !check.OK {
			return check.Reason
		}
		return ""
	})
}

func agentRecord() *recordSpec {
	return corefleet.AgentRecord(
		withCommandCatalog(showAgentSummary),
		withCommandCatalog(checkNewAgentRetirement),
		func(cmd *cobra.Command, c *corefleet.Catalog, a Agent, _ bool) error {
			return reportAgentSaved(cmd, catalogOwner(c), a)
		},
	)
}

func catalogOwner(c *corefleet.Catalog) *Catalog { return c.Owner().(*Catalog) }

func withCatalogGet[T any](f func(*Catalog, string) (T, bool)) func(*corefleet.Catalog, string) (T, bool) {
	return func(c *corefleet.Catalog, name string) (T, bool) { return f(catalogOwner(c), name) }
}

func withCatalogSave[T any](f func(*Catalog, T) error) func(*corefleet.Catalog, T) error {
	return func(c *corefleet.Catalog, record T) error { return f(catalogOwner(c), record) }
}

func withCommandCatalog[T any](f func(*cobra.Command, *Catalog, T) error) func(*cobra.Command, *corefleet.Catalog, T) error {
	return func(cmd *cobra.Command, c *corefleet.Catalog, record T) error { return f(cmd, catalogOwner(c), record) }
}

type recordSpec = corefleet.RecordSpec
type typedRecord[T any] = corefleet.TypedRecord[T]
type kindFlag = corefleet.KindFlag
type verbDoc = corefleet.VerbDoc
type aliasDoc = corefleet.AliasDoc

func newRecordSpec[T any](record typedRecord[T]) *recordSpec { return corefleet.NewRecordSpec(record) }

// recordOf returns a kind's registered write surface. A kind without one has
// no generic verbs, so asking is a programming error.
func recordOf(kind string) (kindSpec, *recordSpec) {
	spec, ok := kindByName(kind)
	if !ok || spec.Record == nil {
		panic(fmt.Sprintf("fleet: kind %q has no record spec", kind))
	}
	return spec, spec.Record
}

func newShow(kind string, opts []Option) *cobra.Command {
	_, r := recordOf(kind)
	return corefleet.NewShow(kind, r, func() *corefleet.Catalog { return New(opts...).Catalog })
}

func newAdd(kind string, opts []Option) *cobra.Command {
	_, r := recordOf(kind)
	return corefleet.NewAdd(kind, r, func() *corefleet.Catalog { return New(opts...).Catalog })
}

func newSet(kind string, opts []Option) *cobra.Command {
	spec, r := recordOf(kind)
	return corefleet.NewSet(kind, spec.Plural, r, func() *corefleet.Catalog { return New(opts...).Catalog })
}

func strFlag[T any](name, path, add, set string, field func(*T) *string) kindFlag {
	return corefleet.StrFlag(name, path, add, set, field)
}
func intFlag[T any](name, path, add, set string, field func(*T) *int) kindFlag {
	return corefleet.IntFlag(name, path, add, set, field)
}
func int64Flag[T any](name, path, add, set string, field func(*T) *int64) kindFlag {
	return corefleet.Int64Flag(name, path, add, set, field)
}
func floatFlag[T any](name, path, add, set string, field func(*T) *float64) kindFlag {
	return corefleet.FloatFlag(name, path, add, set, field)
}
func boolFlag[T any](name, path, add, set string, field func(*T) *bool) kindFlag {
	return corefleet.BoolFlag(name, path, add, set, field)
}
func listFlag[T any](name, path, add, set string, apply func(*T, []string) error) kindFlag {
	return corefleet.ListFlag(name, path, add, set, apply)
}
func recFlag[T, V any](name, path, add, set string, define func(fs *pflag.FlagSet, p *V, name, help string), apply func(*T, V) error) kindFlag {
	return corefleet.RecFlag(name, path, add, set, define, apply)
}

var defineString = corefleet.DefineString

func withCommandSaved[T any](f func(*cobra.Command, *Catalog, T, bool) error) func(*cobra.Command, *corefleet.Catalog, T, bool) error {
	return func(cmd *cobra.Command, c *corefleet.Catalog, record T, set bool) error {
		return f(cmd, catalogOwner(c), record, set)
	}
}
