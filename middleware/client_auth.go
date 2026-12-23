package middleware

import (
	"context"
	"strings"
	"sync"
	"time"

	log "github.com/xraph/go-utils/log"

	"github.com/xraph/forge"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/principal"
	authclient "github.com/xraph/authsome/sdk/go"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/user"
)

type rawTokenKey struct{}

// WithRawToken stores the raw bearer token in context so downstream services
// can forward it to other services (e.g. TwinOS → Portal for user-scoped ops).
func WithRawToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, rawTokenKey{}, token)
}

// RawTokenFrom extracts the raw bearer token from context.
func RawTokenFrom(ctx context.Context) (string, bool) {
	token, ok := ctx.Value(rawTokenKey{}).(string)
	return token, ok && token != ""
}

type clientSessionHintKey struct{}

// clientSessionHint is what ClientAutoRefreshMiddleware needs to decide whether
// to rotate, recorded by ClientAuthMiddleware while it still has the
// introspection response in hand.
//
// Client mode has no session store, so there is no *session.Session on context
// the way engine mode has one — the token's expiry is only ever known from the
// introspection response, and only at the moment it is read.
type clientSessionHint struct {
	token     string
	expiresAt time.Time
	// fromCookie records that the credential arrived in a cookie rather than
	// an Authorization header. Only a browser needs this service to refresh on
	// its behalf; an API client holding its own refresh token does not, and
	// rotating underneath one would invalidate the token it is still using.
	fromCookie bool
}

func withClientSessionHint(ctx context.Context, h clientSessionHint) context.Context {
	return context.WithValue(ctx, clientSessionHintKey{}, h)
}

func clientSessionHintFrom(ctx context.Context) (clientSessionHint, bool) {
	h, ok := ctx.Value(clientSessionHintKey{}).(clientSessionHint)
	return h, ok
}

// introspectCacheEntry holds a cached introspection result.
type introspectCacheEntry struct {
	resp      *authclient.IntrospectResponse
	expiresAt time.Time
}

// ClientAuthMiddleware validates tokens by calling the remote authsome server.
// Opaque tokens are validated via the /v1/introspect endpoint. Results are
// cached briefly to avoid per-request HTTP calls.
//
// This middleware sets the same context keys as the engine-based AuthMiddleware
// (WithUser, WithUserID, WithAppID, WithOrgID, WithSessionID, WithAuthMethod)
// so downstream code works identically regardless of which middleware is used.
//
// A token issued to an OAuth2 client is held back here too: a route sees no
// caller until RequireScope admits the token's scopes.
//
// bind is optional and at most one is read. It carries the DPoP validator this
// service enforces RFC 9449 with. Enforcement is a property of the token, not
// of the service holding it, so a token whose introspection response carries a
// cnf claim needs a proof here exactly as it would at the identity server.
// Pass no config and a bound token is refused outright, because a service that
// cannot check a binding must not admit it unchecked.
func ClientAuthMiddleware(client *authclient.Client, logger log.Logger, bind ...SessionBindingConfig) forge.Middleware {
	cacheMu := &sync.RWMutex{}
	cache := make(map[string]*introspectCacheEntry)
	cacheTTL := 30 * time.Second

	var bindCfg SessionBindingConfig
	if len(bind) > 0 {
		bindCfg = bind[0]
	}

	// An identity server too old to send principal_kind sends no delegated
	// flag either, so every token reads as the user's own and the
	// delegated-session guard can't fire. That fails open; say so once.
	var warnNoPrincipalKind sync.Once

	return func(next forge.Handler) forge.Handler {
		return func(ctx forge.Context) error {
			installDPoPRequestScope(ctx)
			scheme, token := extractCredential(ctx.Request(), "")
			if token == "" {
				return next(ctx)
			}

			goCtx := ctx.Context()
			goCtx = WithRawToken(goCtx, token)

			// Check cache first
			cacheMu.RLock()
			entry, cached := cache[token]
			cacheMu.RUnlock()

			var resp *authclient.IntrospectResponse

			if cached && time.Now().Before(entry.expiresAt) {
				resp = entry.resp
			} else {
				// Call introspect endpoint
				var err error
				resp, err = client.Introspect(goCtx, token)
				if err != nil {
					// Warn (not Debug): the request had a token —
					// the operator carried a session cookie, signed
					// in, has every reason to expect auth — but we
					// couldn't verify it. Common causes: identity is
					// restarting, identity is unreachable, the
					// introspect HTTP call timed out. Without
					// surfacing the underlying error, the downstream
					// "no authenticated user" 500 is indistinguishable
					// from "session expired", and the operator
					// debugs the wrong layer for an hour. The
					// request still proceeds unauthenticated so a
					// transient blip doesn't pin the whole service.
					logger.Warn("client auth: introspect failed; request will proceed unauthenticated",
						log.String("error", err.Error()),
						log.String("path", ctx.Request().URL.Path),
						log.String("method", ctx.Request().Method),
					)
					ctx.WithContext(goCtx)
					return next(ctx)
				}

				// Cache the result
				cacheMu.Lock()
				cache[token] = &introspectCacheEntry{
					resp:      resp,
					expiresAt: time.Now().Add(cacheTTL),
				}
				// Evict stale entries periodically (simple approach)
				if len(cache) > 1000 {
					now := time.Now()
					for k, v := range cache {
						if now.After(v.expiresAt) {
							delete(cache, k)
						}
					}
				}
				cacheMu.Unlock()
			}

			if !resp.Active {
				ctx.WithContext(goCtx)
				return next(ctx)
			}

			if resp.PrincipalKind == "" {
				warnNoPrincipalKind.Do(func() {
					logger.Warn("client auth: the identity server sent no principal_kind, so agent and delegated tokens " +
						"can't be told apart from the user's own and the delegated-session guard won't refuse them; " +
						"upgrade the identity server")
				})
			}

			// RFC 9449 section 7.3: introspection reports the binding in
			// cnf, and enforcing it is this service's job. An unbound
			// token returns from here on one string comparison and takes
			// the path it took before DPoP existed.
			if dpopErr := enforceDPoP(ctx, bindCfg, introspectJKT(resp), scheme, token, resp.AppID, resp.SessionID, logger); dpopErr != nil {
				return dpopErr
			}

			// Set context from introspect response
			base := goCtx
			goCtx = setContextFromIntrospect(goCtx, resp)
			goCtx = WithAuthMethod(goCtx, "session")
			goCtx = withClientSessionHint(goCtx, clientSessionHint{
				token:      token,
				expiresAt:  parseIntrospectExpiry(resp.ExpiresAt),
				fromCookie: scheme == schemeCookie,
			})

			// The token names its user, but it was issued to an OAuth2
			// client for a set of scopes. Park it, as engine mode does.
			if issuedToOAuthClient(resp) {
				sess := oauthSessionFromIntrospect(goCtx, resp)
				// Introspection doesn't say which machine a token belongs
				// to. A session naming none must not pass for a caller.
				if sess.IsHumanPrincipal() {
					goCtx = WithSession(goCtx, sess)
				}
				goCtx = WithPendingOAuthSession(base, &PendingOAuthSession{Session: sess, installed: goCtx})
			}
			ctx.WithContext(goCtx)
			return next(ctx)
		}
	}
}

// issuedToOAuthClient reports whether an introspected token belongs to an
// OAuth2 client rather than to its user's own sign-in.
//
// An identity server older than v1.13.1 sends no client_id, only the token's
// scopes, and a user's own sign-in has none. A delegated token has scopes and
// no client_id on every version: engine mode installs it and leaves it to the
// delegated-session guard, so this does too.
func issuedToOAuthClient(resp *authclient.IntrospectResponse) bool {
	return resp.ClientID != "" || (resp.Scope != "" && !resp.Delegated)
}

// oauthSessionFromIntrospect builds the part of the session that RequireScope
// and a handler checking scopes read. There is no session row in client mode.
// installed is the context setContextFromIntrospect built from resp.
func oauthSessionFromIntrospect(installed context.Context, resp *authclient.IntrospectResponse) *session.Session {
	sess := &session.Session{
		ClientID:      resp.ClientID,
		Scopes:        strings.Fields(resp.Scope),
		Audience:      resp.Aud,
		PrincipalKind: principal.Kind(resp.PrincipalKind),
		DPoPJKT:       introspectJKT(resp),
		ExpiresAt:     parseIntrospectExpiry(resp.ExpiresAt),
	}
	sess.ID, _ = SessionIDFrom(installed)
	sess.AppID, _ = AppIDFrom(installed)
	sess.OrgID, _ = OrgIDFrom(installed)
	sess.EnvID, _ = EnvIDFrom(installed)
	sess.UserID, _ = UserIDFrom(installed)
	return sess
}

// parseIntrospectExpiry reads the expiry an introspection response reports.
// A missing or unparseable value yields the zero time, which callers read as
// "expiry unknown" and decline to act on rather than treating as expired.
func parseIntrospectExpiry(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// introspectJKT reads the confirmation thumbprint out of an introspection
// response. Empty means the identity server reported an unbound token, which
// is also what an identity server too old to send cnf reports.
func introspectJKT(resp *authclient.IntrospectResponse) string {
	if resp == nil || resp.Cnf == nil {
		return ""
	}
	return resp.Cnf.Jkt
}

// setContextFromIntrospect populates the middleware context from an introspect response.
func setContextFromIntrospect(ctx context.Context, resp *authclient.IntrospectResponse) context.Context {
	if resp.UserID != "" {
		if parsed, err := id.ParseUserID(resp.UserID); err == nil {
			ctx = WithUserID(ctx, parsed)
		}
	}

	if resp.AppID != "" {
		if parsed, err := id.ParseAppID(resp.AppID); err == nil {
			ctx = WithAppID(ctx, parsed)
		}
	}

	if resp.OrgID != "" {
		if parsed, err := id.ParseOrgID(resp.OrgID); err == nil {
			ctx = WithOrgID(ctx, parsed)
			if resp.AppID != "" {
				ctx = forge.WithScope(ctx, forge.NewOrgScope(resp.AppID, resp.OrgID))
			}
		}
	} else if resp.AppID != "" {
		ctx = forge.WithScope(ctx, forge.NewAppScope(resp.AppID))
	}

	if resp.SessionID != "" {
		if parsed, err := id.ParseSessionID(resp.SessionID); err == nil {
			ctx = WithSessionID(ctx, parsed)
		}
	}

	if resp.EnvID != "" {
		if parsed, err := id.ParseEnvironmentID(resp.EnvID); err == nil {
			ctx = WithEnvID(ctx, parsed)
		}
	}

	// The identity server says whether the token acts for user_id without
	// being that user's own sign-in. There is no session row here for the
	// guard to read, so the answer goes on the context. An identity server
	// that predates the field never sends it, and its tokens read as the
	// user's own.
	if resp.Delegated {
		ctx = withDelegatedCaller(ctx)
	}

	// Set user if available
	if resp.User != nil {
		if parsed, err := id.ParseUserID(resp.User.ID); err == nil {
			u := &user.User{
				ID:        parsed,
				Email:     resp.User.Email,
				FirstName: resp.User.FirstName,
				LastName:  resp.User.LastName,
				Username:  resp.User.Username,
			}
			ctx = WithUser(ctx, u)
		}
	}

	return ctx
}
