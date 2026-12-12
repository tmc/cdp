// Package scriptbrowser lets commands in this module run a cdpscript.Engine
// against a browser they already own.
//
// The hook stays internal so external callers share a browser through
// cdpscript.WithRemoteTab instead of depending on chromedp context internals.
package scriptbrowser

import "context"

type borrowKey struct{}

// Borrow returns a copy of ctx marked so that a cdpscript.Engine executing
// with it runs against the browser attached to ctx instead of launching its
// own. The engine does not close a borrowed browser. If ctx carries no
// browser, the engine launches its own as usual.
func Borrow(ctx context.Context) context.Context {
	return context.WithValue(ctx, borrowKey{}, true)
}

// Borrowed reports whether ctx was marked by Borrow.
func Borrowed(ctx context.Context) bool {
	b, _ := ctx.Value(borrowKey{}).(bool)
	return b
}
