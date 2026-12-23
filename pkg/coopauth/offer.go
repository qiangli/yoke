package coopauth

import "context"

// OfferCaller carries verified stamp data separately from the tool arguments.
// A local or peer call has no signed relationship.
type OfferCaller struct{ User, Relation string }
type offerKey struct{}

func WithOfferCaller(ctx context.Context, caller OfferCaller) context.Context {
	return context.WithValue(ctx, offerKey{}, caller)
}
func CallerFromOffer(ctx context.Context) (OfferCaller, bool) {
	caller, ok := ctx.Value(offerKey{}).(OfferCaller)
	return caller, ok
}
