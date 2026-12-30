package offer

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/jsonschema-go/jsonschema"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/broker"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/cligw"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
)

func init() { broker.RegisterOfferRunner(runOffer) }

// runOffer uses K2's definition to bind one call and never accepts a caller
// supplied target. The broker supplies the authenticated principal.
func runOffer(ctx context.Context, rec broker.OfferRecord, args map[string]any) (json.RawMessage, any, error) {
	var d ToolDefinition
	if err := json.Unmarshal(rec.Definition, &d); err != nil {
		return nil, nil, err
	}
	// What this call starts later asks the same question: the model an offer
	// names may be served by an agent tool.
	if rec.ShareAgent || ownCall(ctx) {
		ctx = cligw.WithAgentShared(ctx)
	} else {
		ctx = cligw.WithNoAgent(ctx)
	}
	if !cligw.MayStartAgent(ctx) && rec.WorkSet == "" && startsAgent(fleet.New(), d) {
		return nil, nil, fmt.Errorf("%s starts an agent on this computer, and an agent can read the files there. The owner of the computer allows it with: bashy offer %s --share-agent", d.Name, d.Name)
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := validateInput(d, args); err != nil {
		return nil, nil, err
	}
	switch d.Class {
	case "model", "agent":
		if !cligw.OwnerCall(ctx) {
			if err := plainCallerArgs(d.Class, args); err != nil {
				return nil, nil, err
			}
		}
		var argv []string
		var err error
		if d.Class == "agent" {
			argv, err = agentOfferArgv(d, rec.TokenCap, args)
		} else {
			argv, err = d.OneShotArgv(args)
		}
		if err != nil {
			return nil, nil, err
		}
		cmd := broker.MCPCommand()
		if d.Class == "agent" {
			cmd = chat.MCPAgentCommand()
		}
		out, stderr, code := cmd.Run(ctx, argv, "", "")
		if code != 0 {
			return nil, nil, fmt.Errorf("offered %s failed: %s", d.Class, strings.TrimSpace(stderr))
		}
		var value json.RawMessage = []byte(out)
		if !json.Valid(value) {
			return nil, nil, fmt.Errorf("offered %s returned invalid JSON", d.Class)
		}
		var envelope struct {
			Usage any `json:"usage"`
		}
		_ = json.Unmarshal(value, &envelope)
		return value, envelope.Usage, nil
	case "tool":
		if rec.WorkSet != "" {
			return runWork(ctx, rec, args)
		}
		cat := fleet.New()
		t, c, err := offeredCommand(cat, d.Name)
		if err != nil {
			return nil, nil, err
		}
		argv, err := toolArgs(d, args)
		if err != nil {
			return nil, nil, err
		}
		result, err := cligw.RunOfferedTool(ctx, t, c, argv, cat)
		if err != nil {
			return nil, nil, err
		}
		value, err := json.Marshal(result)
		if err != nil {
			return nil, nil, err
		}
		return value, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown offer class %q", d.Class)
}

// ownCall reports whether the owner calls: from this computer, or signed in to
// the same account on another one.
func ownCall(ctx context.Context) bool {
	caller, ok := coopauth.CallerFromOffer(ctx)
	return cligw.OwnerCall(ctx) || ok && caller.Relation == coopauth.RelOwner
}

// startsAgent decides by what runs, not by the class name. The offer and every
// call ask it, so an earlier offer or a changed command is judged too.
func startsAgent(cat *fleet.Catalog, d ToolDefinition) bool {
	switch d.Class {
	case "model":
		return cat.ModelNeedsAgent(d.Name)
	case "tool":
		t, c, err := offeredCommand(cat, d.Name)
		return err == nil && cat.RunsAgent(t, c)
	}
	return true
}

// offeredCommand finds the command that an offer of class tool runs.
func offeredCommand(cat *fleet.Catalog, name string) (fleet.Tool, fleet.ToolCommand, error) {
	if _, found := cat.Command(name); found {
		c, err := cat.RegisteredOfferCommand(name)
		if err != nil {
			return fleet.Tool{}, c, err
		}
		t, ok := cat.Tool(fleet.OffersTool)
		if !ok {
			return t, c, fmt.Errorf("offers tool unavailable")
		}
		return t, c, nil
	}
	toolName, command, qualified := strings.Cut(name, ":")
	if t, ok := cat.Tool(toolName); ok {
		if c, found := t.Command(command); qualified && found {
			return t, c, nil
		}
		if !qualified && len(t.Commands) == 1 {
			return t, t.Commands[0], nil
		}
	}
	var t fleet.Tool
	var c fleet.ToolCommand
	var ok bool
	if !qualified {
		tools, _ := cat.Tools(true)
		for _, candidate := range tools {
			if candidate.Name == fleet.OffersTool {
				continue
			}
			if command, found := candidate.Command(name); found {
				if ok {
					return t, c, fmt.Errorf("several tools declare %s", name)
				}
				t, c, ok = candidate, command, true
			}
		}
	}
	if !ok {
		return t, c, fmt.Errorf("offered command unavailable")
	}
	return t, c, nil
}

// plainCallerArgs admits another caller's arguments to a model or an agent only
// where they are read as text. An argument that the command would open as a file
// of this computer, or that is not known here, is refused.
func plainCallerArgs(class string, args map[string]any) error {
	for name, value := range args {
		switch name {
		case class, "prompt", "system", "instruction", "timeout", "max-tokens", "token_cap":
			continue
		case "schema":
			if s, ok := value.(string); ok && (strings.TrimSpace(s) == "" || strings.HasPrefix(strings.TrimSpace(s), "{")) {
				continue
			}
			return fmt.Errorf("argument schema: host paths are refused for peer calls; give the JSON Schema itself, starting with {")
		}
		return fmt.Errorf("argument %s: host paths are refused for peer calls; put the text into the instruction", name)
	}
	return nil
}

func agentOfferArgv(d ToolDefinition, cap int64, args map[string]any) ([]string, error) {
	if cap <= 0 {
		return nil, fmt.Errorf("agent offer has no token cap")
	}
	if n, ok := args["token_cap"]; ok {
		var requested float64
		switch v := n.(type) {
		case float64:
			requested = v
		case int:
			requested = float64(v)
		case int64:
			requested = float64(v)
		default:
			return nil, fmt.Errorf("invalid token_cap")
		}
		if requested > float64(cap) || requested <= 0 {
			return nil, fmt.Errorf("token_cap exceeds offer cap")
		}
	}
	args["token_cap"] = cap
	return d.OneShotArgv(args)
}

func validateInput(d ToolDefinition, args map[string]any) error {
	raw, err := json.Marshal(d.Input)
	if err != nil {
		return err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return err
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return err
	}
	if err := resolved.Validate(args); err != nil {
		return fmt.Errorf("offer arguments: %w", err)
	}
	return nil
}

// toolArgs keeps the typed definition as the source of accepted argument names.
func toolArgs(d ToolDefinition, input map[string]any) ([]string, error) {
	props, _ := d.Input["properties"].(map[string]any)
	keys := make([]string, 0, len(input))
	for k := range input {
		if _, ok := props[k]; !ok {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var argv []string
	for _, k := range keys {
		v := input[k]
		switch x := v.(type) {
		case string:
			argv = append(argv, "--"+k, x)
		case float64, bool:
			argv = append(argv, "--"+k, fmt.Sprint(x))
		default:
			return nil, fmt.Errorf("invalid argument %q", k)
		}
	}
	return argv, nil
}
