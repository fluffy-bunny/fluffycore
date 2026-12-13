// Package authstate lets the reference-token interceptor learn whether the JWT interceptor
// it wraps actually authenticated the request, or let it through as anonymous.
//
// The reference-token interceptor puts a Tracker on the context it hands to the JWT
// interceptor; the JWT interceptor calls MarkAnonymous on every branch that lets a request
// through as anonymous. Without a Tracker on the context, MarkAnonymous does nothing, so the
// JWT interceptor behaves exactly as before when used on its own.
//
// It is internal so this signal is not part of the module's public API.
package authstate

import (
	"context"
	"sync/atomic"
)

type trackerKey struct{}

// Tracker records whether the request fell back to anonymous.
type Tracker struct {
	anonymous atomic.Bool
}

// WithTracker returns ctx carrying a new Tracker, and that Tracker.
func WithTracker(ctx context.Context) (context.Context, *Tracker) {
	t := &Tracker{}
	return context.WithValue(ctx, trackerKey{}, t), t
}

// MarkAnonymous records, on the Tracker carried by ctx (if any), that the request is
// proceeding as anonymous rather than authenticated.
func MarkAnonymous(ctx context.Context) {
	if t, ok := ctx.Value(trackerKey{}).(*Tracker); ok && t != nil {
		t.anonymous.Store(true)
	}
}

// Anonymous reports whether MarkAnonymous was called for this Tracker.
func (t *Tracker) Anonymous() bool {
	return t != nil && t.anonymous.Load()
}
