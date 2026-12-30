package fleet

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/qiangli/bash/interp"
	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/atlas"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
)

const (
	OffersTool  = "offers"
	offersModel = "registered-commands"
	offersAgent = "registered-offers"
)

// OfferError reports the record or field that made an offer ineligible.
type OfferError struct{ Name, Reason string }

func (e *OfferError) Error() string { return fmt.Sprintf("cannot offer %q: %s", e.Name, e.Reason) }

// InternalOfferName identifies command surfaces owned by the shell. Embedders
// supply their additional mounted names through WithReservedNames.
func (c *Catalog) InternalOfferName(name string) error {
	reason := ""
	switch {
	case name == OffersTool || name == offersModel || name == offersAgent:
		reason = "internal offer routing record"
	case slices.Contains([]string{"bash", "bashy", "bash#", "bash++", "bashsharp", "bashpp"}, strings.ToLower(name)), interp.IsBuiltin(name):
		reason = "internal shell verb or interpreter"
	case slices.Contains(atlas.GNUCoreutilsUpstream(), name):
		reason = "coreutils command"
	default:
		if _, ok := atlas.Lookup(name); ok || slices.Contains(reservedCommandWords, name) {
			reason = "internal bashy command"
		} else if c.cfg.reservedName != nil {
			if holder, taken := c.cfg.reservedName(name); taken {
				reason = "internal command: " + holder
			}
		}
	}
	if reason != "" {
		return &OfferError{name, reason}
	}
	return nil
}

// ArgumentSchema projects the record through the same schema used by direct MCP tools.
func ArgumentSchema(s CommandSchema) tool.ArgSchema {
	var out tool.ArgSchema
	for _, p := range s.Positionals {
		p.Default = normalizeOfferDefault(p.Type, p.Default)
		out.Positionals = append(out.Positionals, tool.ArgParameter(p))
	}
	for _, f := range s.Flags {
		f.Default = normalizeOfferDefault(f.Type, f.Default)
		out.Flags = append(out.Flags, tool.ArgFlag(f))
	}
	return out
}

func normalizeOfferDefault(typ, text string) string {
	if text != "" {
		if v, err := corefleet.CanonicalArgValue(typ, text); err == nil {
			return v
		}
	}
	return text
}

// RegisteredOfferCommand materializes the slash runner contract for one record.
func (c *Catalog) RegisteredOfferCommand(name string) (ToolCommand, error) {
	if err := c.InternalOfferName(name); err != nil {
		return ToolCommand{}, err
	}
	r, ok := c.Command(name)
	if !ok {
		return ToolCommand{}, &OfferError{name, "no registered command"}
	}
	if err := c.InternalOfferName(r.Name); err != nil {
		return ToolCommand{}, err
	}
	if strings.HasPrefix(r.Name, "-") || strings.ContainsAny(r.Name, "{}") || len(strings.Fields(r.Name)) != 1 {
		return ToolCommand{}, &OfferError{name, "invalid exec command name"}
	}
	if err := r.Validate(c.cfg.reservedName); err != nil {
		return ToolCommand{}, &OfferError{name, err.Error()}
	}
	if r.Args == nil {
		return ToolCommand{}, &OfferError{name, "missing typed args schema"}
	}
	return ToolCommand{Name: name, Description: r.Synopsis, Args: r.Args, Mode: ToolCommandPrint, Slash: name + " {args}", Exec: "bashy " + r.Name + " {args}", Effects: r.Effects, Timeout: r.Timeout, Unit: r.Unit, Output: r.Output}, nil
}

// SetRegisteredOffers replaces the generated overlay with the complete selected
// set. Validation finishes before the single atomic tool write.
func (c *Catalog) SetRegisteredOffers(names []string) error {
	t, ok := c.Tool(OffersTool)
	if !ok || t.Binary() != "bashy" {
		return fmt.Errorf("fleet: missing bashy offers tool")
	}
	t.Commands = nil
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		cmd, err := c.RegisteredOfferCommand(name)
		if err != nil {
			return err
		}
		t.Commands = append(t.Commands, cmd)
	}
	// Create the ordinary binding only on hosts that publish a command.
	// Writing commands last leaves an interrupted first publication inert.
	if len(t.Commands) > 0 {
		m, found := c.Model(offersModel)
		if found && (m.Name != offersModel || m.Provider != OffersTool) {
			return fmt.Errorf("fleet: offer model name %q already in use", offersModel)
		}
		a, ok := c.Agent(offersAgent)
		if ok && (a.Name != offersAgent || a.Tool != OffersTool || a.Model != offersModel) {
			return fmt.Errorf("fleet: offer agent name %q already in use", offersAgent)
		}
		if !found {
			if err := c.SaveModel(Model{Name: offersModel, Kind: ModelKindLocal, Source: ModelSourceLocal, Provider: OffersTool}); err != nil {
				return err
			}
		}
		if !ok {
			if err := c.SaveAgent(Agent{Name: offersAgent, Tool: OffersTool, Model: offersModel}); err != nil {
				return err
			}
		}
	}
	return c.SaveChanged(dirTools, t.Name, t, t, []string{"commands"})
}

// OfferArgv renders a JSON argument object as literal CLI operands. The shell
// binds the record again at dispatch. Use explicit boolean values and terminate
// the flag list before positionals, including operands that look like flags.
func OfferArgv(s CommandSchema, raw string) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var input map[string]any
	if err := dec.Decode(&input); err != nil || input == nil {
		return nil, fmt.Errorf("expected a JSON argument object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after arguments")
	}
	schema := ArgumentSchema(s)
	// Each flag is encoded explicitly (including false). Let the shared binder
	// normalize the JSON scalar before adding its CLI spelling.
	flags := schema.Flags
	schema.Flags = nil
	argv := []string{}
	for _, f := range flags {
		value, present := input[f.Name]
		if !present {
			if f.Required {
				return nil, fmt.Errorf("missing required argument %q", f.Name)
			}
			continue
		}
		param := tool.ArgParameter{Name: f.Name, Type: f.Type, Required: true, Enum: f.Enum}
		flagInput := map[string]any{f.Name: value}
		normalized, err := (tool.ArgSchema{Positionals: []tool.ArgParameter{param}}).Argv(flagInput)
		if err != nil {
			return nil, err
		}
		argv = append(argv, "--"+f.Name+"="+normalized[0])
		delete(input, f.Name)
	}
	operands, err := schema.Argv(input)
	if err != nil {
		return nil, err
	}
	if len(operands) > 0 {
		argv = append(argv, "--")
		argv = append(argv, operands...)
	}
	return argv, nil
}

// IsOffers reports whether t is the hidden tool that runs offered registered
// commands on the door. It keeps that one mechanism check in the fleet
// package, so the gateway carries no tool-name branch.
func IsOffers(t Tool) bool { return t.Name == OffersTool }

// RunsAgent reports whether cmd of t starts an agent, or may start one: the
// caller's text is then a task for a program that can read this computer's
// files. Sharing such a command with other people needs the owner's switch
// (--share-agent). When it cannot tell, the answer is yes. An agent that a
// program of the owner's own starts inside is not visible here.
func (c *Catalog) RunsAgent(t Tool, cmd ToolCommand) bool {
	if cmd.Mode == ToolCommandHTTP {
		return false
	}
	words := append(strings.Fields(cmd.Exec), cmd.ExecArgv...)
	if IsOffers(t) {
		r, ok := c.Command(cmd.Name)
		if !ok || r.Tool != "" {
			return true
		}
		words = append(slices.Clone(r.Exec), r.Script)
		if r.Download != nil {
			words = append(words, r.Name)
		}
	} else if t.IsCLI() || t.CLI.Launch.Exec != "" || t.CLI.Launch.SteerExec != "" {
		return true
	}
	return c.namesAgent(words)
}

// AnswersOnly reports whether the gateway starts t with its own tools off, so
// that a request gets text back and the program opens no file of this
// computer. It is read from the arguments the tool declares for the gateway;
// a tool that declares none, or that speaks ACP there, does not count.
func AnswersOnly(t Tool) bool {
	l := t.CLI.Launch
	modes := []string{"cold"}
	switch strings.TrimSpace(l.Warm) {
	case "acp":
		return false
	case "stdin-stream-json":
		modes = append(modes, "stream")
	}
	for _, mode := range modes {
		off := false
		for _, step := range l.GatewayArgs {
			if step.When != "" && step.When != mode || step.Action == "remove" || step.Action == "remove-pair" {
				continue
			}
			i := slices.Index(step.Args, "--tools")
			off = off || slices.Contains(step.Args, "{tools_off}") || i >= 0 && i+1 < len(step.Args) && step.Args[i+1] == ""
		}
		if !off {
			return false
		}
	}
	return true
}

// ModelNeedsAgent reports whether only agents with their own tools on can
// serve the model name. The gateway decides again for each request.
func (c *Catalog) ModelNeedsAgent(name string) bool {
	m, ok := c.Model(name)
	if !ok || m.Kind != ModelKindSubscription {
		return false // a local engine or an API answers, or nobody does
	}
	agents, _ := c.Agents()
	for _, a := range agents {
		if bound, ok := c.Model(a.Model); ok && bound.Name == m.Name {
			if t, ok := c.Tool(a.Tool); ok && AnswersOnly(t) {
				return false
			}
		}
	}
	return true
}

// namesAgent reports whether any word names the program of an agent tool,
// alone, in a path or in a line of a script. bashy itself is one of them: it
// starts agents.
func (c *Catalog) namesAgent(words []string) bool {
	tools, errs := c.Tools(true)
	if len(tools) == 0 || len(errs) > 0 {
		return true // an agent may be among the entries that could not be read
	}
	programs := []string{"bashy"}
	for _, t := range tools {
		if t.IsCLI() || t.CLI.Launch.Exec != "" || t.CLI.Launch.SteerExec != "" {
			if p := programWords(t.Binary()); len(p) > 0 && p[len(p)-1] != "bashy" {
				programs = append(programs, p[len(p)-1], strings.ToLower(t.Name))
			}
		}
	}
	for _, text := range words {
		for _, word := range programWords(text) {
			for _, p := range programs {
				if word == p || strings.HasPrefix(word, p+"-") {
					return true
				}
			}
		}
	}
	return false
}

// programWords splits text into the names a program could be called by,
// without the folders before them and the Windows ending after them.
func programWords(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r > 127)
	})
	if n := len(words); n > 1 && slices.Contains([]string{"exe", "cmd", "bat", "ps1"}, words[n-1]) {
		words = words[:n-1]
	}
	return words
}
