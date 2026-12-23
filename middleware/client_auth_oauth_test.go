package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	log "github.com/xraph/go-utils/log"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xraph/forge"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	authclient "github.com/xraph/authsome/sdk/go"
)

// A client-mode service parks a token issued to an OAuth2 client as engine
// mode does: no caller until RequireScope admits the scopes it holds.
func TestClientAuth_ParksOAuthClientTokens(t *testing.T) {
	const ok, unauthorized, forbidden = http.StatusOK, http.StatusUnauthorized, http.StatusForbidden
	cases := map[string]struct {
		resp authclient.IntrospectResponse
		// The answers of a route with no scope, one that takes any OAuth2
		// token, one that names a held scope and one that names a missing one.
		plain, any, held, missing int
	}{
		"OAuth client": {
			authclient.IntrospectResponse{ClientID: "acme", Scope: "openid read", PrincipalKind: "user"},
			unauthorized, ok, ok, forbidden,
		},
		"OAuth client with no scopes": {
			authclient.IntrospectResponse{ClientID: "acme", PrincipalKind: "user"},
			unauthorized, ok, forbidden, forbidden,
		},
		"OAuth client, identity server that sends no client_id": {
			authclient.IntrospectResponse{Scope: "openid read", PrincipalKind: "user"},
			unauthorized, ok, ok, forbidden,
		},
		"user's own sign-in": {
			authclient.IntrospectResponse{PrincipalKind: "user"},
			ok, ok, ok, ok,
		},
		// Introspection doesn't name a machine caller, so RequireAuth has
		// nobody to let in, whatever the scope says.
		"OAuth client acting as itself": {
			authclient.IntrospectResponse{ClientID: "acme", Scope: "read", PrincipalKind: "service_account"},
			unauthorized, unauthorized, unauthorized, forbidden,
		},
		"token exchange, left to the delegated-session guard": {
			authclient.IntrospectResponse{Scope: "read", PrincipalKind: "user", Delegated: true},
			ok, ok, ok, ok,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			userID := id.NewUserID()
			resp := tc.resp
			resp.Active, resp.UserID, resp.AppID = true, userID.String(), id.NewAppID().String()
			resp.SessionID = id.NewSessionID().String()
			resp.User = &authclient.IntrospectUser{ID: resp.UserID, Email: "client@test.com"}
			if resp.PrincipalKind != "user" {
				resp.UserID, resp.User = "", nil
			}
			identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)
			}))
			t.Cleanup(identity.Close)

			router := forge.NewRouter()
			router.Use(middleware.ClientAuthMiddleware(authclient.NewClient(identity.URL), log.NewNoopLogger()))
			whoami := func(ctx forge.Context) error {
				uid, hasID := middleware.UserIDFrom(ctx.Context())
				u, hasUser := middleware.UserFrom(ctx.Context())
				if !hasID || !hasUser || uid != userID || u.ID != userID {
					return ctx.NoContent(http.StatusTeapot)
				}
				return ctx.NoContent(http.StatusOK)
			}
			requireAuth := middleware.RequireAuth()
			require.NoError(t, router.GET("/plain", whoami, forge.WithMiddleware(requireAuth)))
			require.NoError(t, router.GET("/any", whoami, forge.WithMiddleware(middleware.RequireScope(), requireAuth)))
			require.NoError(t, router.GET("/held", whoami, forge.WithMiddleware(middleware.RequireScope("read"), requireAuth)))
			require.NoError(t, router.GET("/missing", whoami, forge.WithMiddleware(middleware.RequireScope("read", "billing"), requireAuth)))
			// A public route must not see the user the token names either.
			seen := true
			require.NoError(t, router.GET("/public", func(ctx forge.Context) error {
				_, hasID := middleware.UserIDFrom(ctx.Context())
				_, hasUser := middleware.UserFrom(ctx.Context())
				_, hasSession := middleware.SessionIDFrom(ctx.Context())
				seen = hasID || hasUser || hasSession
				return ctx.NoContent(http.StatusOK)
			}))

			// Twice, so the answer cached from the first call is covered too.
			for range 2 {
				assert.Equal(t, tc.plain, get(router, "/plain").Code, "no scope named")
				assert.Equal(t, tc.any, get(router, "/any").Code, "any OAuth2 token")
				assert.Equal(t, tc.held, get(router, "/held").Code, "a held scope")
				assert.Equal(t, tc.missing, get(router, "/missing").Code, "a missing scope")
				assert.Equal(t, http.StatusOK, get(router, "/public").Code)
				assert.Equal(t, tc.plain == ok, seen, "a public route sees the caller only when a plain route would admit it")
			}
		})
	}
}

// A handler behind RequireScope can read which client called and with what.
func TestClientAuth_AdmittedOAuthSessionIsOnTheContext(t *testing.T) {
	sessionID := id.NewSessionID()
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(authclient.IntrospectResponse{
			Active: true, UserID: id.NewUserID().String(), AppID: id.NewAppID().String(), SessionID: sessionID.String(),
			ClientID: "acme", Scope: "openid read", Aud: []string{"https://api.example.com"}, PrincipalKind: "user",
		})
	}))
	t.Cleanup(identity.Close)
	router := forge.NewRouter()
	router.Use(middleware.ClientAuthMiddleware(authclient.NewClient(identity.URL), log.NewNoopLogger()))
	require.NoError(t, router.GET("/x", func(ctx forge.Context) error {
		sess, ok := middleware.SessionFrom(ctx.Context())
		require.True(t, ok)
		assert.Equal(t, sessionID, sess.ID)
		assert.Equal(t, "acme", sess.ClientID)
		assert.Equal(t, []string{"openid", "read"}, sess.Scopes)
		assert.Equal(t, []string{"https://api.example.com"}, sess.Audience)
		return ctx.NoContent(http.StatusOK)
	}, forge.WithMiddleware(middleware.RequireScope("read"))))
	assert.Equal(t, http.StatusOK, get(router, "/x").Code)
}
