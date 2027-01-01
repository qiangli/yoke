package meet

import (
	"context"
	"net/http"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// MountOptions configures the room when a host other than `meet serve` mounts it.
type MountOptions struct {
	// Gate wraps every room-shaped route. Nil means the default two-entrance
	// rule: ungated on direct loopback, cloud-vouched otherwise, 403 for anyone
	// else.
	//
	// An embedder that has ALREADY authenticated the caller passes a
	// pass-through. It must, because mounting the room under a path prefix
	// requires stamping X-Forwarded-Prefix so the SPA renders the right
	// <base href> — and ArrivedViaCloud is DEFINED as that header being present,
	// so the default gate would read a freshly-mounted loopback request as
	// "arrived via cloud" and 403 the machine owner on their own machine.
	Gate func(http.Handler) http.Handler

	// Names are further host names the operator gave this server. Only the
	// default gate uses them; an embedder checks names in front of its own.
	Names []string

	// Actor optionally resolves the verified acting human for an embedded
	// mount (for example, a paired device or cloud relationship checked by the
	// host console) before actorOf falls back to coopauth or the host OS user.
	Actor func(*http.Request) string

	// Relationship optionally returns the verified cloud relationship resolved
	// by an embedder (such as webconsole's consoleGate) before a mount rewrites
	// paths or wraps the handler.
	Relationship func(*http.Request) (coopauth.Relationship, bool)
}

// Handler is the web room as an http.Handler: the embedded SPA at /, the JSON
// API under /api/, and the /observe WebSocket — the same mux `meet serve`
// listens with.
//
// It exists so a host other than the cobra command can serve the room. The
// first such host is the browser e2e harness (web/e2e), which must serve THIS
// checkout's SPA rather than whatever binary happens to be installed —
// otherwise the tests would silently pass against someone else's build. An
// embedder (outpost, a desktop shell) is the same shape.
//
// The SPA is only present when built with -tags meetspa; without it the
// handler still serves the API and explains the missing UI at /.
func Handler(ctx context.Context) http.Handler {
	return HandlerWith(ctx, MountOptions{})
}

// HandlerWith is Handler with the embedder's options. See MountOptions.
func HandlerWith(ctx context.Context, opts MountOptions) http.Handler {
	return newServeHandler(ctx, opts)
}

// StewardDashboard lets the console supply its embedded board components to
// the tray's standalone Meet listener without importing the console from Meet.
var StewardDashboard func(context.Context) http.Handler
