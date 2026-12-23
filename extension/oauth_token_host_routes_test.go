package extension_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xraph/forge"
	forgeauth "github.com/xraph/forge/extensions/auth"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/authprovider"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/plugin"
	"github.com/xraph/authsome/rbac"
	authclient "github.com/xraph/authsome/sdk/go"
	"github.com/xraph/authsome/tokenformat"
	"github.com/xraph/authsome/user"
)

// The app that embeds authsome guards its own routes, in one of several ways,
// or runs elsewhere and guards them in client mode. An OAuth client's token
// for a platform owner passes none of them unless the route takes its scopes.
func TestHostRoutes_OAuthClientTokenNeedsTheRoutesScope(t *testing.T) {
	for name, jwtTokens := range map[string]bool{"opaque": false, "jwt": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			jwtFmt, err := tokenformat.NewJWT(tokenformat.JWTConfig{
				SigningMethod: jwt.SigningMethodHS256, SigningKey: []byte("test-signing-key-0123456789abcdef"),
			})
			require.NoError(t, err)
			var opts []authsome.Option
			if jwtTokens {
				opts = append(opts, authsome.WithDefaultTokenFormat(jwtFmt))
			}
			app, ext := newFullExtensionWithAuthRegistry(t, opts...)
			eng := ext.Engine()
			reg := eng.AuthRegistry()
			require.NotNil(t, reg)
			appID := eng.PlatformAppID()

			owner := &user.User{
				ID: id.NewUserID(), AppID: appID, Email: "owner@example.com",
				EmailVerified: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
			}
			require.NoError(t, eng.Store().CreateUser(ctx, owner))
			role, err := eng.GetRoleBySlug(ctx, appID, rbac.PlatformOwnerSlug)
			require.NoError(t, err)
			require.NoError(t, eng.AddPermission(ctx, appID, &rbac.Permission{RoleID: role.ID, Action: "*", Resource: "*"}))
			require.NoError(t, eng.AssignUserRole(ctx, appID, &rbac.UserRole{UserID: owner.ID.String(), RoleID: role.ID}))
			mint := func(clientID string, scopes ...string) string {
				sess, sessErr := account.NewSession(appID, owner.ID, account.SessionConfig{TokenTTL: time.Hour, RefreshTokenTTL: time.Hour})
				require.NoError(t, sessErr)
				sess.ClientID, sess.Scopes, sess.Roles = clientID, scopes, []string{rbac.PlatformOwnerSlug}
				if jwtTokens {
					sess.Token, sessErr = jwtFmt.GenerateAccessToken(tokenformat.TokenClaims{
						UserID: owner.ID.String(), AppID: appID.String(), SessionID: sess.ID.String(),
						ClientID: clientID, Scopes: scopes, IssuedAt: time.Now(), ExpiresAt: sess.ExpiresAt,
					})
					require.NoError(t, sessErr)
				}
				require.NoError(t, eng.Store().CreateSession(ctx, sess))
				return sess.Token
			}

			shared := map[string][]forge.Middleware{
				"require-auth":       {middleware.RequireAuth()},
				"require-role":       {middleware.RequireAnyRole(eng, rbac.PlatformOwnerSlug)},
				"require-permission": {middleware.RequirePermission(eng, "manage", "app")},
			}
			provider, err := reg.Get("session")
			require.NoError(t, err)
			embedded := map[string][]forge.Middleware{
				"registry":        {reg.Middleware("session")},
				"registry-cookie": {reg.Middleware("session-cookie")},
				"registry-role": {reg.MiddlewareWithRequirement(forgeauth.Requirement{
					Providers: []string{"session"}, Roles: []string{rbac.PlatformOwnerSlug},
				})},
				"session-guard": plugin.SessionGuard(eng),
				"provider":      {provider.(*authprovider.SessionProvider).Middleware()},
			}
			for guard, mw := range shared {
				embedded[guard] = mw
			}

			// Each guard gets three routes: on its own, and behind a scope the
			// token holds and one it lacks.
			mount := func(router forge.Router, guards map[string][]forge.Middleware) {
				ok := func(c forge.Context) error { return c.NoContent(http.StatusOK) }
				for guard, mw := range guards {
					require.NotEmpty(t, mw, guard)
					for prefix, scope := range map[string][]forge.Middleware{
						"/plain/": nil, "/held/": {middleware.RequireScope("openid")}, "/missing/": {middleware.RequireScope("openid", "billing")},
					} {
						all := append(append([]forge.Middleware{}, scope...), mw...)
						require.NoError(t, router.GET(prefix+guard, ok, forge.WithMiddleware(all...)))
					}
				}
			}
			check := func(router http.Handler, guards map[string][]forge.Middleware) {
				call := func(path, token string) int {
					req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
					if token != "" {
						req.Header.Set("Authorization", "Bearer "+token)
					}
					w := httptest.NewRecorder()
					router.ServeHTTP(w, req)
					return w.Code
				}
				for guard := range guards {
					assert.Equal(t, http.StatusUnauthorized, call("/plain/"+guard, ""), "%s: nobody", guard)
					assert.Equal(t, http.StatusUnauthorized, call("/plain/"+guard, mint("third-party", "openid")), "%s: the client's token", guard)
					assert.Equal(t, http.StatusOK, call("/held/"+guard, mint("third-party", "openid")), "%s: the client's token, scope held", guard)
					assert.Equal(t, http.StatusForbidden, call("/missing/"+guard, mint("third-party", "openid")), "%s: the client's token, scope missing", guard)
					for _, prefix := range []string{"/plain/", "/held/", "/missing/"} {
						assert.Equal(t, http.StatusOK, call(prefix+guard, mint("")), "%s%s: the owner's own session", prefix, guard)
					}
				}
			}

			t.Run("embedded", func(t *testing.T) {
				router := app.Router()
				router.UseGlobal(ext.Middlewares()...)
				mount(router, embedded)
				check(router, embedded)

				t.Run("client mode", func(t *testing.T) {
					identity := httptest.NewServer(router)
					t.Cleanup(identity.Close)
					remote := forge.NewRouter()
					remote.Use(middleware.ClientAuthMiddleware(
						authclient.NewClient(identity.URL+"/authsome", authclient.WithToken(mint(""))), forge.NewNoopLogger()))
					mount(remote, shared)
					check(remote, shared)
				})
			})
		})
	}
}
