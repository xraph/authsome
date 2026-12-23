package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/xraph/forge"

	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/tokenformat"
)

// ──────────────────────────────────────────────────
// Token introspection (RFC 7662)
// ──────────────────────────────────────────────────

func (a *API) registerIntrospectRoutes(router forge.Router) error {
	// A resource server introspects with its own credential (a secret key
	// or a session); nobody probes tokens anonymously.
	g := router.Group("/v1", forge.WithGroupTags("introspection"), forge.WithGroupMiddleware(middleware.RequireAuth()))
	rlCfg := a.engine.Config().RateLimit

	introspectOpts := make([]forge.RouteOption, 0, 7) //nolint:mnd // base options + rate limit
	introspectOpts = append(introspectOpts,
		// Agent-safe: introspection only reads a token's state, and it is a
		// POST only so the token travels in the body rather than the URL.
		middleware.AgentSafe(),
		forge.WithMiddleware(middleware.RequireScope()),
		forge.WithSummary("Introspect token"),
		forge.WithDescription("Validates a token. Follows RFC 7662 semantics: invalid tokens return {active: false} with 200 status. Requires a secret API key or a session; callers without manage on app see only active, expires_at, user_id, scope, aud and cnf."),
		forge.WithOperationID("introspectToken"),
		forge.WithRequestSchema(IntrospectRequest{}),
		forge.WithResponseSchema(http.StatusOK, "Token introspection result", IntrospectResponse{}),
		forge.WithErrorResponses(),
	)
	introspectOpts = append(introspectOpts, a.rateLimitOpt(rlCfg.IntrospectLimit)...)
	return g.POST("/introspect", a.handleIntrospect, introspectOpts...)
}

func (a *API) handleIntrospect(ctx forge.Context, req *IntrospectRequest) (*IntrospectResponse, error) {
	if req.Token == "" {
		return nil, forge.BadRequest("token is required")
	}

	inactive := &IntrospectResponse{Active: false}

	// Try API key (machine-to-machine auth) before session/JWT paths.
	// Identified by their marker prefix (ask_, sk_*). Public keys (pk_*) are
	// rejected — they are not for authentication.
	if apikey.IsAPIKey(req.Token) {
		if apikey.IsPublicKey(req.Token) {
			return inactive, nil
		}
		return a.introspectAPIKey(ctx, req.Token, inactive)
	}

	// Try JWT first (stateless validation)
	if isJWT(req.Token) {
		claims, err := a.engine.ValidateJWT(req.Token)
		if err != nil {
			return inactive, nil //nolint:nilerr // RFC 7662: invalid token → active=false
		}

		resp := &IntrospectResponse{
			Active:    true,
			UserID:    claims.UserID,
			AppID:     claims.AppID,
			OrgID:     claims.OrgID,
			EnvID:     claims.EnvID,
			SessionID: claims.SessionID,
			ExpiresAt: claims.ExpiresAt.Format(time.RFC3339),
			Audience:  claims.Audience,
			Scope:     strings.Join(claims.Scopes, " "),
			ClientID:  claims.ClientID,
		}
		resp.Confirmation = confirmationFor(claims.DPoPJKT)
		resp.PrincipalKind, resp.Delegated = jwtPrincipal(claims)

		// Optionally resolve user details
		if claims.UserID != "" {
			if u, err := a.engine.ResolveUser(ctx.Context(), claims.UserID); err == nil {
				resp.User = &IntrospectUser{
					ID:        u.ID.String(),
					Email:     u.Email,
					FirstName: u.FirstName,
					LastName:  u.LastName,
					Username:  u.Username,
				}
			}
		}

		return a.introspectionFor(ctx, resp), nil
	}

	// Opaque session token
	sess, err := a.engine.ResolveSessionByToken(ctx.Context(), req.Token)
	if err != nil {
		return inactive, nil //nolint:nilerr // RFC 7662: invalid token → active=false
	}

	resp := &IntrospectResponse{
		Active:    true,
		UserID:    sess.UserID.String(),
		AppID:     sess.AppID.String(),
		SessionID: sess.ID.String(),
		ExpiresAt: sess.ExpiresAt.Format(time.RFC3339),
		Audience:  sess.Audience,
		Scope:     strings.Join(sess.Scopes, " "),
		ClientID:  sess.ClientID,
	}
	resp.Confirmation = confirmationFor(sess.DPoPJKT)
	resp.PrincipalKind = string(sess.Subject().Kind)
	resp.Delegated = sess.IsDelegated()

	if sess.OrgID.String() != "" {
		resp.OrgID = sess.OrgID.String()
	}
	if sess.EnvID.String() != "" {
		resp.EnvID = sess.EnvID.String()
	}

	// Resolve user details
	if u, resolveErr := a.engine.ResolveUser(ctx.Context(), sess.UserID.String()); resolveErr == nil {
		resp.User = &IntrospectUser{
			ID:        u.ID.String(),
			Email:     u.Email,
			FirstName: u.FirstName,
			LastName:  u.LastName,
			Username:  u.Username,
		}
	}

	return a.introspectionFor(ctx, resp), nil
}

// introspectionFor trims a full introspection to what the caller may see.
// A caller that manages the app (the entitlement every admin surface
// checks; "read on user" is held by every user of an app under the warden
// schema and gates nothing) gets everything; anyone else gets what a
// resource server needs to enforce the token (active, expiry, subject,
// scope, audience, and the cnf binding) and nothing about the person.
func (a *API) introspectionFor(ctx forge.Context, full *IntrospectResponse) *IntrospectResponse {
	if !full.Active || a.callerManagesApp(ctx) {
		return full
	}
	return &IntrospectResponse{
		Active:       full.Active,
		UserID:       full.UserID,
		ExpiresAt:    full.ExpiresAt,
		Scope:        full.Scope,
		Audience:     full.Audience,
		Confirmation: full.Confirmation,
		// A resource server needs these to enforce the token, the same as
		// cnf: an agent's or an OAuth client's token otherwise passes for
		// its user's.
		ClientID:      full.ClientID,
		PrincipalKind: full.PrincipalKind,
		Delegated:     full.Delegated,
	}
}

// jwtPrincipal reads the caller's kind off a JWT's pk claim, where empty means
// user, and whether the token acts for its sub without being that user (see
// tokenformat.TokenClaims.IsDelegated).
func jwtPrincipal(claims *tokenformat.TokenClaims) (kind string, delegated bool) {
	if claims.PrincipalKind == "" {
		return string(principal.KindUser), claims.IsDelegated()
	}
	return claims.PrincipalKind, claims.IsDelegated()
}

// callerManagesApp reports whether the authenticated caller holds manage on
// app.
func (a *API) callerManagesApp(ctx forge.Context) bool {
	userID, ok := middleware.UserIDFrom(ctx.Context())
	if !ok {
		return false
	}
	allowed, err := a.engine.HasPermission(ctx.Context(), userID, "manage", "app")
	return err == nil && allowed
}

// confirmationFor builds the cnf claim for a bound token, or nil when the
// token is unbound. RFC 9449 section 7.3: the calling resource server needs
// the thumbprint to enforce the binding itself, since introspection is the
// only thing it can see.
func confirmationFor(jkt string) *IntrospectConfirmation {
	if jkt == "" {
		return nil
	}
	return &IntrospectConfirmation{JKT: jkt}
}

// isJWT detects JWT tokens by the presence of two dots (header.payload.signature).
func isJWT(token string) bool {
	return strings.Count(token, ".") == 2
}

// introspectAPIKey validates a secret API key against the API key store and
// builds an IntrospectResponse mirroring the strategy-based middleware path.
//
// Lookup is appID-agnostic: the keysmith-backed store ignores its appID
// parameter and resolves by prefix alone, which is what introspection needs
// since the caller doesn't know the appID up-front. The verified key carries
// its own AppID, EnvID, and UserID, which we surface in the response.
func (a *API) introspectAPIKey(ctx forge.Context, token string, inactive *IntrospectResponse) (*IntrospectResponse, error) {
	store := a.engine.APIKeyStore()

	prefix := extractAPIKeyPrefix(token)
	if prefix == "" {
		return inactive, nil
	}

	key, err := store.FindByPrefix(ctx.Context(), prefix)
	if err != nil || key == nil {
		return inactive, nil //nolint:nilerr // RFC 7662: invalid token → active=false
	}
	if !apikey.VerifyKey(token, key.KeyHash) {
		return inactive, nil
	}
	if !key.IsValid() {
		return inactive, nil
	}

	// Best-effort touch of last-used so dashboards can surface activity. We
	// deliberately ignore the error — introspection must remain fast and a
	// store hiccup shouldn't fail a valid auth.
	now := time.Now()
	key.LastUsedAt = &now
	if apikey.NeedsRehash(token, key.KeyHash) {
		key.KeyHash = apikey.HashKey(token)
	}
	_ = store.UpdateAPIKey(ctx.Context(), key) //nolint:errcheck // best-effort

	resp := &IntrospectResponse{
		Active:        true,
		AppID:         key.AppID.String(),
		UserID:        key.UserID.String(),
		EnvID:         key.EnvID.String(),
		ExpiresAt:     "",
		PrincipalKind: a.apiKeyPrincipalKind(ctx, key),
	}
	if key.ExpiresAt != nil {
		resp.ExpiresAt = key.ExpiresAt.Format(time.RFC3339)
	}

	if key.UserID.String() != "" {
		if u, resolveErr := a.engine.ResolveUser(ctx.Context(), key.UserID.String()); resolveErr == nil {
			resp.User = &IntrospectUser{
				ID:        u.ID.String(),
				Email:     u.Email,
				FirstName: u.FirstName,
				LastName:  u.LastName,
				Username:  u.Username,
			}
		}
	}

	return a.introspectionFor(ctx, resp), nil
}

// apiKeyPrincipalKind names the kind of caller an API key authenticates. A
// user's key is the user's own credential. A service-account key reports the
// account's registered kind, which may be agent or workload, falling back to
// service_account when the account does not resolve.
func (a *API) apiKeyPrincipalKind(ctx forge.Context, key *apikey.APIKey) string {
	if key.ServiceAccountID.IsNil() {
		return string(principal.KindUser)
	}
	p, err := a.engine.ResolvePrincipal(ctx.Context(), principal.Ref{Kind: principal.KindService, ID: key.ServiceAccountID.String()})
	if err != nil || p == nil || p.Kind == "" {
		return string(principal.KindService)
	}
	return string(p.Kind)
}

// extractAPIKeyPrefix returns the lookup prefix for a raw API key. Mirrors
// plugins/apikey extractPrefix but lives here so the introspect handler
// doesn't depend on the plugin (which may not be registered).
func extractAPIKeyPrefix(raw string) string {
	const prefixHexLen = 8
	markers := []string{
		"sk_test_", "sk_stg_", "sk_live_",
		"pk_test_", "pk_stg_", "pk_live_",
		"ask_",
	}
	for _, m := range markers {
		if strings.HasPrefix(raw, m) {
			need := len(m) + prefixHexLen
			if len(raw) < need {
				return ""
			}
			return raw[:need]
		}
	}
	return ""
}
