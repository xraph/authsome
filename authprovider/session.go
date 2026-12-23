// Package authprovider implements forge auth providers for authsome's
// authentication methods (session, JWT, API key). These providers integrate
// with the forge auth extension's registry so routes can use declarative
// auth options like forge.WithAuth("session").
package authprovider

import (
	"context"
	"net/http"

	log "github.com/xraph/go-utils/log"

	"github.com/xraph/forge"
	"github.com/xraph/forge/extensions/auth"

	authmw "github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/user"
)

// SessionData holds the resolved session and user for bridge middleware
// that converts auth.AuthContext into authsome's context values.
type SessionData struct {
	Session *session.Session
	User    *user.User
}

// CookieNameResolver returns the session cookie name for the current request
// context. Implementations should resolve from dynamic settings (per-app)
// and fall back to the default "authsome_session_token".
type CookieNameResolver func(ctx context.Context) string

// SessionProvider implements auth.AuthProvider for authsome session-based
// authentication. It resolves bearer tokens (from Authorization header or
// session cookie) into sessions and users.
type SessionProvider struct {
	resolveSession    authmw.SessionResolver
	resolveUser       authmw.UserResolver
	resolveCookieName CookieNameResolver
	logger            log.Logger

	// dpopBinding carries the RFC 9449 validator this provider checks bound
	// sessions with. Zero value means no validator, which makes a bound
	// session fail closed here.
	dpopBinding authmw.SessionBindingConfig
}

// NewSessionProvider creates a new session auth provider.
// cookieNameResolver is optional — if nil, defaults to "authsome_session_token".
func NewSessionProvider(
	resolveSession authmw.SessionResolver,
	resolveUser authmw.UserResolver,
	logger log.Logger,
	cookieNameResolver ...CookieNameResolver,
) *SessionProvider {
	p := &SessionProvider{
		resolveSession: resolveSession,
		resolveUser:    resolveUser,
		logger:         logger,
	}
	if len(cookieNameResolver) > 0 && cookieNameResolver[0] != nil {
		p.resolveCookieName = cookieNameResolver[0]
	}
	return p
}

// WithDPoP sets the RFC 9449 enforcement config and returns the provider, so
// engine wiring reads as one expression.
//
// This provider is a second path from a token to an authenticated context. In
// a standard deployment the global auth middleware runs first and rejects a
// bad presentation before this is reached, but enforcement is a property of
// the token rather than of which chain happened to be assembled, so the rule
// is applied here rather than assumed to have run somewhere upstream.
func (p *SessionProvider) WithDPoP(cfg authmw.SessionBindingConfig) *SessionProvider {
	p.dpopBinding = cfg
	return p
}

// Name returns the provider name used in forge.WithAuth("session").
func (p *SessionProvider) Name() string { return "session" }

// Type returns the OpenAPI security scheme type.
func (p *SessionProvider) Type() auth.SecuritySchemeType { return auth.SecurityTypeHTTP }

// Authenticate validates the request and returns the authenticated user.
// It checks the Authorization header first, then falls back to the
// session cookie (resolved from dynamic settings per app).
//
// A token issued to an OAuth2 client authenticates only on a route where
// middleware.RequireScope ran first and admitted it.
func (p *SessionProvider) Authenticate(ctx context.Context, r *http.Request) (*auth.AuthContext, error) {
	// 1. Extract the credential from the Authorization header (Bearer or
	// DPoP), falling back to the session cookie for browser login. The
	// cookie name comes from dynamic settings (per-app), defaulting to
	// "authsome_session_token". Reading it through the middleware's own
	// extractor keeps one parse of the header rather than two that drift.
	cookieName := "authsome_session_token"
	if p.resolveCookieName != nil {
		cookieName = p.resolveCookieName(ctx)
	}
	scheme, token := authmw.ExtractCredentialFromContext(ctx, r, cookieName)

	if token == "" {
		return nil, auth.ErrMissingCredentials
	}

	// 2. Resolve session from token
	sess, err := p.resolveSession(ctx, token)
	if err != nil {
		p.logger.Debug("session auth: invalid token",
			log.String("error", err.Error()),
		)
		return nil, auth.ErrInvalidCredentials
	}

	// 3. A bound session needs a proof, whatever else ran before this.
	if dpopErr := authmw.EnforceDPoPForRequest(
		ctx, p.dpopBinding, r,
		sess.DPoPJKT, scheme, token,
		sess.AppID.String(), sess.ID.String(),
		p.logger,
	); dpopErr != nil {
		p.logger.Warn("session auth: DPoP binding not satisfied",
			log.String("session_id", sess.ID.String()),
		)
		return nil, auth.ErrInvalidCredentials
	}

	// 4. An OAuth2 client's token names its user and carries the user's
	// roles, but it was issued for the scopes the user agreed to. The auth
	// middleware keeps it off the request until RequireScope admits it. This
	// provider resolves the token itself, so it has to ask.
	if !authmw.OAuthSessionAdmitted(ctx, sess) {
		p.logger.Warn("session auth: refusing an OAuth2 client's token, no RequireScope admitted it",
			log.String("session_id", sess.ID.String()),
			log.String("client_id", sess.ClientID),
		)
		return nil, auth.ErrInvalidCredentials
	}

	// 5. A caller that is not a person has no user row to resolve. Answer with
	//    the principal itself.
	//
	//    Without this branch resolveUser("") fails below and every route behind
	//    forge.WithGroupAuth("session") or plugin.SessionGuard answers 401 to a
	//    credential that is otherwise entirely valid, which is what made
	//    service accounts unusable on any guarded route.
	if !sess.IsHumanPrincipal() {
		ref := sess.Subject()
		return &auth.AuthContext{
			Subject:      ref.ID,
			ProviderName: "session",
			Metadata:     map[string]any{"credential_scheme": scheme},
			// Same reasoning as the user branch below: forge's authorizer does
			// set membership over this field, so a route declaring
			// forge.WithAnyRole denies a machine caller until it is populated.
			Roles: sess.Roles,
			Data:  &SessionData{Session: sess},
			Claims: map[string]any{
				"principal_kind": string(ref.Kind),
				"principal_id":   ref.ID,
			},
		}, nil
	}

	// 6. Resolve user from session
	u, err := p.resolveUser(ctx, sess.UserID.String())
	if err != nil {
		p.logger.Debug("session auth: failed to resolve user",
			log.String("user_id", sess.UserID.String()),
			log.String("error", err.Error()),
		)
		return nil, auth.ErrAuthenticationFailed
	}

	return &auth.AuthContext{
		Subject:      u.ID.String(),
		ProviderName: "session",
		Metadata:     map[string]any{"credential_scheme": scheme},
		// Roles were stamped onto the session when it was issued (see
		// engine_session_roles.go). Forge's authorizer does set membership
		// over exactly this field, and its RequireRole interceptors read the
		// same strings from "auth.subject.roles", so a route declaring
		// forge.WithAnyRole("admin") denies everyone until this is populated.
		Roles: sess.Roles,
		Data: &SessionData{
			Session: sess,
			User:    u,
		},
		Claims: map[string]any{
			"email":      u.Email,
			"first_name": u.FirstName,
			"last_name":  u.LastName,
		},
	}, nil
}

// OpenAPIScheme returns the OpenAPI security scheme definition.
func (p *SessionProvider) OpenAPIScheme() auth.SecurityScheme {
	return auth.SecurityScheme{
		Type:         string(auth.SecurityTypeHTTP),
		Description:  "Session-based authentication via Bearer token or auth_token cookie",
		Scheme:       "bearer",
		BearerFormat: "opaque",
	}
}

// Middleware returns HTTP middleware for this provider. The middleware
// resolves authentication and sets both the forge auth context AND the
// authsome middleware context values (UserID, AppID, Session, etc.) so
// existing handlers continue to work unchanged.
func (p *SessionProvider) Middleware() forge.Middleware {
	return func(next forge.Handler) forge.Handler {
		return func(ctx forge.Context) error {
			authCtx, err := p.Authenticate(ctx.Context(), ctx.Request())
			if err != nil {
				return ctx.JSON(http.StatusUnauthorized, map[string]any{
					"error": "authentication required",
					"code":  http.StatusUnauthorized,
				})
			}

			// Set forge auth context
			ctx.Set("auth_context", authCtx)

			// Bridge: set authsome middleware context values
			if data, ok := authCtx.Data.(*SessionData); ok {
				BridgeToContext(ctx, data)
			}

			return next(ctx)
		}
	}
}

// BridgeToContext sets authsome middleware context values from a SessionData.
// This bridges the forge auth system to authsome's middleware context so
// existing handlers using middleware.UserIDFrom() etc. continue to work.
func BridgeToContext(ctx forge.Context, data *SessionData) {
	if data == nil || data.Session == nil {
		return
	}

	goCtx := ctx.Context()
	goCtx = authmw.WithSession(goCtx, data.Session)
	goCtx = authmw.WithSessionID(goCtx, data.Session.ID)
	goCtx = authmw.WithAppID(goCtx, data.Session.AppID)
	goCtx = authmw.WithUserID(goCtx, data.Session.UserID)

	if data.Session.EnvID.Prefix() != "" {
		goCtx = authmw.WithEnvID(goCtx, data.Session.EnvID)
	}
	if imp := data.Session.ImpersonatedBy(); imp.Prefix() != "" {
		goCtx = authmw.WithImpersonator(goCtx, imp)
	}
	if data.Session.OrgID.Prefix() != "" {
		goCtx = authmw.WithOrgID(goCtx, data.Session.OrgID)
		goCtx = forge.WithScope(goCtx, forge.NewOrgScope(
			data.Session.AppID.String(), data.Session.OrgID.String(),
		))
	} else {
		goCtx = forge.WithScope(goCtx, forge.NewAppScope(data.Session.AppID.String()))
	}

	if data.User != nil {
		goCtx = authmw.WithUser(goCtx, data.User)
	}
	// Outside the guard above on purpose. A machine caller has no user, and
	// leaving the auth method unset for it meant a request reached the handler
	// with nothing recording how it got there.
	goCtx = authmw.WithAuthMethod(goCtx, "session")

	ctx.WithContext(goCtx)
}

// RegistryMiddleware creates a registry-backed auth middleware that skips
// CORS preflight (OPTIONS) requests. Use this instead of calling
// registry.Middleware() directly to avoid noisy "failed for all providers"
// warnings from preflight requests.
func RegistryMiddleware(registry auth.Registry, providers ...string) forge.Middleware {
	inner := registry.Middleware(providers...)
	return func(next forge.Handler) forge.Handler {
		return func(ctx forge.Context) error {
			if ctx.Request().Method == http.MethodOptions {
				return next(ctx)
			}
			return inner(next)(ctx)
		}
	}
}

// DefaultSessionCookieName is the cookie SessionProvider falls back to when no
// resolver is configured, and the name the cookie security scheme declares.
//
// Deployments can rename it through the session.cookie_name setting, which is
// why Authenticate resolves it per request. An OpenAPI document has nowhere to
// put "whatever this app configured", so the scheme below declares the default
// and a renamed deployment regenerates its clients.
const DefaultSessionCookieName = "authsome_session_token"

// CookieSessionProvider declares the cookie half of session authentication.
//
// SessionProvider accepts either an Authorization: Bearer header or the
// session cookie, but a single provider yields a single OpenAPI security
// scheme, and its scheme says bearer. A generated client therefore only ever
// sent the header, and the browser flow the server has always supported was
// invisible to every client built from the document.
//
// Registering this alongside SessionProvider declares the other half:
// {apiKey, cookie, authsome_session_token}. Forge's Go generator turns that
// into a typed AuthConfig field plus an opt-in cookie jar, and the TypeScript
// generator into a credentials-carrying transport.
//
// It delegates authentication wholesale, so there is one implementation and
// the two schemes cannot drift into disagreeing about what a valid session is.
type CookieSessionProvider struct {
	*SessionProvider
}

// NewCookieSessionProvider wraps p to declare its cookie scheme.
func NewCookieSessionProvider(p *SessionProvider) *CookieSessionProvider {
	return &CookieSessionProvider{SessionProvider: p}
}

// Name returns the provider name used in forge.WithAuth("session-cookie").
func (p *CookieSessionProvider) Name() string { return "session-cookie" }

// Type returns the OpenAPI security scheme type.
func (p *CookieSessionProvider) Type() auth.SecuritySchemeType { return auth.SecurityTypeAPIKey }

// OpenAPIScheme declares the session cookie by name and location.
func (p *CookieSessionProvider) OpenAPIScheme() auth.SecurityScheme {
	return auth.SecurityScheme{
		Type:        string(auth.SecurityTypeAPIKey),
		Description: "Session authentication via the session cookie set at sign-in.",
		In:          "cookie",
		Name:        DefaultSessionCookieName,
	}
}
