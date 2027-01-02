package feed

import "context"

// Windows keeps the default handling of a stop request.
func guardSignals(ctx context.Context) (context.Context, func()) { return ctx, func() {} }
