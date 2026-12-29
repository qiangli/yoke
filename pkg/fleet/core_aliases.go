package fleet

import corefleet "github.com/qiangli/yoke/pkg/core/fleet"

const (
	ACPReadOnlyNone             = corefleet.ACPReadOnlyNone
	ArgsToken                   = corefleet.ArgsToken
	BaseURLOriginToken          = corefleet.BaseURLOriginToken
	BaseURLPathToken            = corefleet.BaseURLPathToken
	BaseURLToken                = corefleet.BaseURLToken
	BillingFlat                 = corefleet.BillingFlat
	BillingFlatThenMetered      = corefleet.BillingFlatThenMetered
	BillingFree                 = corefleet.BillingFree
	BillingMetered              = corefleet.BillingMetered
	DialectBash                 = corefleet.DialectBash
	DialectBashPP               = corefleet.DialectBashPP
	FlatPlanDiscountDen         = corefleet.FlatPlanDiscountDen
	FlatPlanDiscountNum         = corefleet.FlatPlanDiscountNum
	GOCacheToken                = corefleet.GOCacheToken
	KindAgent                   = corefleet.KindAgent
	KindApp                     = corefleet.KindApp
	KindCommand                 = corefleet.KindCommand
	KindHost                    = corefleet.KindHost
	KindModel                   = corefleet.KindModel
	KindPerson                  = corefleet.KindPerson
	KindResource                = corefleet.KindResource
	KindResourceKind            = corefleet.KindResourceKind
	KindService                 = corefleet.KindService
	KindSkill                   = corefleet.KindSkill
	KindTool                    = corefleet.KindTool
	ModelKindAPI                = corefleet.ModelKindAPI
	ModelKindLocal              = corefleet.ModelKindLocal
	ModelKindSubscription       = corefleet.ModelKindSubscription
	ModelSourceCloud            = corefleet.ModelSourceCloud
	ModelSourceLocal            = corefleet.ModelSourceLocal
	ModelToken                  = corefleet.ModelToken
	PermissionAsk               = corefleet.PermissionAsk
	PermissionAuto              = corefleet.PermissionAuto
	PermissionDeny              = corefleet.PermissionDeny
	PermissionReview            = corefleet.PermissionReview
	PromptToken                 = corefleet.PromptToken
	SessionToken                = corefleet.SessionToken
	StateDirToken               = corefleet.StateDirToken
	ToolCommandArgBoolean       = corefleet.ToolCommandArgBoolean
	ToolCommandArgInteger       = corefleet.ToolCommandArgInteger
	ToolCommandArgJSONFile      = corefleet.ToolCommandArgJSONFile
	ToolCommandArgMaxLen        = corefleet.ToolCommandArgMaxLen
	ToolCommandArgString        = corefleet.ToolCommandArgString
	ToolCommandHTTP             = corefleet.ToolCommandHTTP
	ToolCommandPrint            = corefleet.ToolCommandPrint
	ToolCommandTUI              = corefleet.ToolCommandTUI
	ToolCredentialModelProvider = corefleet.ToolCredentialModelProvider
	ToolKindCLI                 = corefleet.ToolKindCLI
	ToolKindFunc                = corefleet.ToolKindFunc
	ToolKindSystem              = corefleet.ToolKindSystem
	ToolKindWeb                 = corefleet.ToolKindWeb
	WorkspaceToken              = corefleet.WorkspaceToken
)

type (
	Agent                 = corefleet.Agent
	AgentBinding          = corefleet.AgentBinding
	AgentFile             = corefleet.AgentFile
	AgentInstruction      = corefleet.AgentInstruction
	AgentLedger           = corefleet.AgentLedger
	AgentRole             = corefleet.AgentRole
	Command               = corefleet.Command
	CommandDownload       = corefleet.CommandDownload
	GatewayArgStep        = corefleet.GatewayArgStep
	LaunchVars            = corefleet.LaunchVars
	Model                 = corefleet.Model
	ModelHost             = corefleet.ModelHost
	Tool                  = corefleet.Tool
	ToolAuth              = corefleet.ToolAuth
	ToolCLI               = corefleet.ToolCLI
	ToolCommand           = corefleet.ToolCommand
	ToolCommandHTTPAction = corefleet.ToolCommandHTTPAction
	ToolCommandHTTPArg    = corefleet.ToolCommandHTTPArg
	ToolCommandStep       = corefleet.ToolCommandStep
	ToolDecoder           = corefleet.ToolDecoder
	ToolLaunch            = corefleet.ToolLaunch
	ToolLinux             = corefleet.ToolLinux
	ToolUnsafe            = corefleet.ToolUnsafe
	ToolUnsafeEnv         = corefleet.ToolUnsafeEnv
	ToolVersion           = corefleet.ToolVersion
	ToolWatchdog          = corefleet.ToolWatchdog
)

var (
	BindGOCache          = corefleet.BindGOCache
	ParseCommand         = corefleet.ParseCommand
	ReservedCommandWords = corefleet.ReservedCommandWords
)

var (
	decodeMap            = corefleet.DecodeMap
	editPaths            = corefleet.EditPaths
	emit                 = corefleet.Emit
	entryPath            = corefleet.EntryPath
	firstNonEmpty        = corefleet.FirstNonEmpty
	isOverlay            = corefleet.IsOverlay
	looksLikePath        = corefleet.LooksLikePath
	mergeAliases         = corefleet.MergeAliases
	mergeOverlay         = corefleet.MergeOverlay
	names                = corefleet.EntryNames
	removeEntry          = corefleet.RemoveEntry
	renameOver           = corefleet.RenameOver
	ringLocal            = corefleet.RingLocal
	sourceWarnings       = corefleet.SourceWarnings
	storeErr             = corefleet.StoreErr
	validName            = corefleet.ValidName
	writeEntry           = corefleet.WriteEntry
	reservedCommandWords = corefleet.ReservedCommandWords()
)

type (
	parseErr = corefleet.ParseErr
	yamlMap  = corefleet.YamlMap
)

func sortedKeys[V any](m map[string]V) []string { return corefleet.SortedKeys(m) }

type AliasCollision = corefleet.AliasCollision

var indirectType = corefleet.IndirectType
var yamlName = corefleet.YamlName
var schemaType = corefleet.SchemaType
var namedIdentityField = corefleet.NamedIdentityField
var writeJSON = corefleet.WriteJSON

var isPathLike = corefleet.IsPathLike

const helpDisplay = corefleet.HelpDisplay

func ValidEffort(e string) error { return corefleet.ValidEffort(e) }
