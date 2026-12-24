package middleware

import (
	"context"

	"github.com/xraph/forge"

	"github.com/xraph/authsome/session"
)

// OAuth2 access tokens are sessions that carry a ClientID. Such a session is
// not an ordinary login: it was issued to a third party for a set of scopes,
// and it must only reach handlers that were written to check those scopes.
// The auth middleware therefore parks it instead of installing it, and a
// route opts in with RequireScope, which admits the session when it holds
// the scopes the route names. A route nobody tagged sees no session at all,
// which is the safe failure: a resource that forgot to declare its scopes
// refuses OAuth2 tokens rather than honouring them unconditionally.

// PendingOAuthSession is an OAuth2-issued session the auth middleware
// resolved but has not admitted to the request.
type PendingOAuthSession struct {
	Session *session.Session
	// installed is the request context with the session and everything the
	// middleware resolved alongside it (user, principal, scope) in place,
	// ready to be adopted once a route admits the session.
	installed context.Context
}

// WithPendingOAuthSession parks p on ctx. The auth middleware calls it; tests
// call it to stand in for the middleware.
func WithPendingOAuthSession(ctx context.Context, p *PendingOAuthSession) context.Context {
	return context.WithValue(ctx, ctxKeyPendingOAuth, p)
}

// PendingOAuthSessionFrom returns the parked OAuth2 session, if any.
func PendingOAuthSessionFrom(ctx context.Context) (*PendingOAuthSession, bool) {
	p, ok := ctx.Value(ctxKeyPendingOAuth).(*PendingOAuthSession)
	return p, ok && p != nil
}

// parkOAuthSession keeps an OAuth2-issued session out of the request
// context until a RequireScope route admits it. base is the context before
// the middleware installed anything; installed is the fully built one. Any
// other session is returned installed, as before.
func parkOAuthSession(base, installed context.Context) context.Context {
	sess, ok := SessionFrom(installed)
	if !ok || sess == nil || sess.ClientID == "" {
		return installed
	}
	return WithPendingOAuthSession(base, &PendingOAuthSession{Session: sess, installed: installed})
}

// withAdmittedOAuthSession records that a RequireScope route admitted sess.
func withAdmittedOAuthSession(ctx context.Context, sess *session.Session) context.Context {
	return context.WithValue(ctx, ctxKeyAdmittedOAuth, sess)
}

func admittedOAuthSessionFrom(ctx context.Context) (*session.Session, bool) {
	sess, ok := ctx.Value(ctxKeyAdmittedOAuth).(*session.Session)
	return sess, ok && sess != nil
}

// OAuthSessionAdmitted reports whether sess may act on this request. An
// ordinary session always may. A session issued to an OAuth2 client may only
// once RequireScope has admitted that same session, so code that resolves a
// token itself, rather than reading what the auth middleware installed, asks
// here before it honours one.
func OAuthSessionAdmitted(ctx context.Context, sess *session.Session) bool {
	if sess == nil {
		return false
	}
	if sess.ClientID == "" {
		return true
	}
	admitted, ok := admittedOAuthSessionFrom(ctx)
	return ok && !sess.ID.IsNil() && admitted.ID == sess.ID && admitted.ClientID == sess.ClientID
}

// HasScopes reports whether sess holds every scope in scopes.
func HasScopes(sess *session.Session, scopes ...string) bool {
	if sess == nil {
		return false
	}
	have := make(map[string]bool, len(sess.Scopes))
	for _, s := range sess.Scopes {
		have[s] = true
	}
	for _, s := range scopes {
		if !have[s] {
			return false
		}
	}
	return true
}

// RequireScope admits a parked OAuth2 session to the route when it holds
// every named scope, and answers 403 insufficient_scope when it does not
// (RFC 6750 section 3.1). With no scopes named, any OAuth2 session is
// admitted. An ordinary session, or no session, passes through untouched:
// the route's own authentication rules still apply to those.
//
// It can run more than once on a request, on a group and again on a route,
// and the token has to hold the scopes of each.
//
// It has to run before anything that needs the caller: RequireAuth, a
// permission check, or the "session" provider in forge's auth registry. Run
// after one of those, the token has already been refused.
func RequireScope(scopes ...string) forge.Middleware {
	return func(next forge.Handler) forge.Handler {
		return func(ctx forge.Context) error {
			// An earlier RequireScope already admitted the session, and
			// installing it dropped the pending one. Its scopes still have to
			// cover this route's.
			if admitted, ok := admittedOAuthSessionFrom(ctx.Context()); ok {
				if !HasScopes(admitted, scopes...) {
					return insufficientScope(ctx)
				}
				return next(ctx)
			}
			pending, ok := PendingOAuthSessionFrom(ctx.Context())
			if !ok {
				return next(ctx)
			}
			if !HasScopes(pending.Session, scopes...) {
				return insufficientScope(ctx)
			}
			if pending.installed != nil {
				ctx.WithContext(pending.installed)
			} else {
				// A pending session placed directly (tests, custom
				// middleware) carries no prepared context; install the
				// identity the session itself names.
				goCtx := WithSession(ctx.Context(), pending.Session)
				goCtx = WithSessionID(goCtx, pending.Session.ID)
				goCtx = WithAppID(goCtx, pending.Session.AppID)
				if !pending.Session.UserID.IsNil() {
					goCtx = WithUserID(goCtx, pending.Session.UserID)
				}
				ctx.WithContext(goCtx)
			}
			ctx.WithContext(withAdmittedOAuthSession(ctx.Context(), pending.Session))
			return next(ctx)
		}
	}
}

func insufficientScope(ctx forge.Context) error {
	ctx.SetHeader("WWW-Authenticate", `Bearer error="insufficient_scope"`)
	return forge.NewHTTPError(403, "the token does not hold the scope this resource requires") //nolint:mnd // HTTP status
}
