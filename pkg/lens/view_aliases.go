package lens

import "github.com/qiangli/yoke/pkg/lens/view"

type (
	TreeEntry   = view.TreeEntry
	ViewOptions = view.ViewOptions
)

var (
	GraphViews  = view.GraphViews
	Walk        = view.Walk
	Render      = view.Render
	PullGraph   = view.PullGraph
	PullQuery   = view.PullQuery
	RenderGraph = view.RenderGraph
	graphRow    = view.GraphRow
)
