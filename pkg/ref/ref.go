// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

// Package ref exposes the reference grammar implemented in pkg/core/ref.
package ref

import "github.com/qiangli/yoke/pkg/core/ref"

type (
	Kind              = ref.Kind
	Ref               = ref.Ref
	Shape             = ref.Shape
	Node              = ref.Node
	ScopeLookup       = ref.ScopeLookup
	Resolver          = ref.Resolver
	ResolverFunc      = ref.ResolverFunc
	Registry          = ref.Registry
	RunSources        = ref.RunSources
	RunLifecycle      = ref.RunLifecycle
	RunSourceResolver = ref.RunSourceResolver
	AppRunner         = ref.AppRunner
	AppResolver       = ref.AppResolver
	Locator           = ref.Locator
)

const (
	KB           = ref.KB
	Todo         = ref.Todo
	Sprint       = ref.Sprint
	Run          = ref.Run
	Meet         = ref.Meet
	MB           = ref.MB
	Bus          = ref.Bus
	Agent        = ref.Agent
	Person       = ref.Person
	Host         = ref.Host
	Tool         = ref.Tool
	Model        = ref.Model
	Skill        = ref.Skill
	Episode      = ref.Episode
	Role         = ref.Role
	Out          = ref.Out
	Chat         = ref.Chat
	App          = ref.App
	Resource     = ref.Resource
	ResourceKind = ref.ResourceKind
	Unknown      = ref.Unknown

	URNPrefix = ref.URNPrefix

	ShapeSlug = ref.ShapeSlug
	ShapeSeq  = ref.ShapeSeq
	ShapeUID  = ref.ShapeUID
)

var (
	ErrNotRef       = ref.ErrNotRef
	ErrUnknownKind  = ref.ErrUnknownKind
	ErrEmptyID      = ref.ErrEmptyID
	ErrInvalidAppID = ref.ErrInvalidAppID
	ErrNotFound     = ref.ErrNotFound
	ErrNoResolver   = ref.ErrNoResolver
)

func Kinds() []Kind { return ref.Kinds() }

func KindNames() []string { return ref.KindNames() }

func Known(k Kind) bool { return ref.Known(k) }

func Format(kind Kind, id string) string { return ref.Format(kind, id) }

func URN(kind Kind, id string) string { return ref.URN(kind, id) }

func Parse(s string) (Ref, error) { return ref.Parse(s) }

func ShapeOf(local string) Shape { return ref.ShapeOf(local) }

func SplitScope(id string) (scope, local string) { return ref.SplitScope(id) }

func Is(s string) bool { return ref.Is(s) }

func NewNode(kind Kind, id string) Node { return ref.NewNode(kind, id) }

func NewRegistry() *Registry { return ref.NewRegistry() }

func SplitAppID(value string) (command, id string, err error) {
	return ref.SplitAppID(value)
}

func NewAppResolver(commands []string, runner AppRunner) *AppResolver {
	return ref.NewAppResolver(commands, runner)
}

// RegisterLocatorScheme declares a provider's scheme; see pkg/core/ref.
func RegisterLocatorScheme(scheme string) { ref.RegisterLocatorScheme(scheme) }

func ParseLocator(s string) (Locator, error) { return ref.ParseLocator(s) }

func ParseLocatorWithSchemes(s string, extra map[string]bool) (Locator, error) {
	return ref.ParseLocatorWithSchemes(s, extra)
}
