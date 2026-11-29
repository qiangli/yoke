package fleet

import corefleet "github.com/qiangli/yoke/pkg/core/fleet"

// The persisted argument schema of a registered command (`args:` in the
// record, `--set args.…` on the CLI). It is the OPERATOR's declaration of
// the arguments a command accepts — typed positionals, named flags, enums,
// defaults — so the shell can bind and validate an invocation BEFORE the
// script body (or program) is entered, and a bad call fails with a message
// about the argument instead of whatever the body does with garbage.
//
// The split is load-bearing and there is exactly one binder: yoke owns the
// RECORD — persistence, the canonical YAML, and refusing an invalid schema
// loudly at write time (`commands add/set`) and at `commands verify`; the
// shell (sh's interp.CommandSchema, handed over through the CommandResolver
// as ResolvedCommand.Schema) owns the one bind/validate-input step at
// dispatch. The three types here mirror interp's field for field, so the
// host's adapter is a plain copy and the two halves cannot disagree about
// what a schema says. Nothing in this file binds an argv.
//
// A record WITHOUT `args:` (every record written before the schema existed)
// is untouched: nil here, absent from the canonical YAML, and the shell's
// pre-schema pass-through contract applies exactly.
//
// The two literal checks below (a default converts to its declared type and
// sits in its enum; an enum entry is in the canonical spelling the binder
// compares against) are the write-time half of what the binder does with
// INPUT at run time: the binder converts a value and then matches the
// canonical form against the enum, so a record whose own literals cannot
// pass that step would fail every invocation. Refusing it when it is
// written is the loud-schema rule; it is not a second binder.

const (
	ArgTypeString = corefleet.ArgTypeString
	ArgTypeInt    = corefleet.ArgTypeInt
	ArgTypeFloat  = corefleet.ArgTypeFloat
	ArgTypeBool   = corefleet.ArgTypeBool
)

type CommandSchema = corefleet.CommandSchema

type CommandParameter = corefleet.CommandParameter

type CommandFlag = corefleet.CommandFlag

var CommandSchemaTypes = corefleet.CommandSchemaTypes
