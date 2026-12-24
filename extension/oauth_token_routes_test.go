package extension_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/tokenformat"
	"github.com/xraph/authsome/user"
)

// oauthTokenRoutes are the guarded routes an OAuth client's token may get an
// answer from other than 401 or 403, and why.
var oauthTokenRoutes = map[string]string{
	"GET /authsome/v1/oauth/userinfo":              "takes the openid scope",
	"POST /authsome/v1/oauth/userinfo":             "takes the openid scope",
	"GET /authsome/v1/billing/plans":               "the plans on sale, nothing of the user's",
	"GET /authsome/v1/billing/plans/:planId":       "one plan, nothing of the user's",
	"GET /authsome/v1/billing/invoices/:invoiceId": "looks the invoice up, then refuses a request with no user",
}

// otherCredentialRoutes refuse the owner's plain session too: they take a
// credential or a context of their own.
var otherCredentialRoutes = regexp.MustCompile(`/scim/v2/|/oauth/register/|/admin/agents/policy$|/principals/`)

var routeParam = regexp.MustCompile(`:[A-Za-z]+`)

// An OAuth client's token holding only openid gets nothing from the REST API
// on its user's authority, admin routes included. This boots the real
// extension and tries every route that refuses an anonymous call. The same
// requests under the user's own session show each route was really reached.
func TestExtension_OAuthClientTokenReachesNoGuardedRoute(t *testing.T) {
	for name, tc := range map[string]struct{ jwtTokens, authRegistry bool }{
		"opaque": {}, "opaque with the auth registry": {authRegistry: true},
		"jwt": {jwtTokens: true}, "jwt with the auth registry": {jwtTokens: true, authRegistry: true},
	} {
		t.Run(name, func(t *testing.T) {
			jwtTokens, boot := tc.jwtTokens, newFullExtension
			if tc.authRegistry {
				boot = newFullExtensionWithAuthRegistry
			}
			ctx := context.Background()
			jwtFmt, err := tokenformat.NewJWT(tokenformat.JWTConfig{
				SigningMethod: jwt.SigningMethodHS256, SigningKey: []byte("test-signing-key-0123456789abcdef"),
			})
			require.NoError(t, err)
			var opts []authsome.Option
			if jwtTokens {
				opts = append(opts, authsome.WithDefaultTokenFormat(jwtFmt))
			}
			app, ext := boot(t, opts...)
			eng := ext.Engine()
			appID := eng.PlatformAppID()
			router := app.Router()
			router.UseGlobal(ext.Middlewares()...)

			owner := &user.User{
				ID: id.NewUserID(), AppID: appID, Email: "owner@example.com", FirstName: "Owner",
				EmailVerified: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
			}
			require.NoError(t, eng.Store().CreateUser(ctx, owner))
			role, err := eng.GetRoleBySlug(ctx, appID, rbac.PlatformOwnerSlug)
			require.NoError(t, err)
			require.NoError(t, eng.AddPermission(ctx, appID, &rbac.Permission{RoleID: role.ID, Action: "*", Resource: "*"}))
			require.NoError(t, eng.AssignUserRole(ctx, appID, &rbac.UserRole{UserID: owner.ID.String(), RoleID: role.ID}))

			// Each call gets a fresh session, since some routes end theirs.
			mint := func(clientID string, scopes ...string) string {
				sess, err := account.NewSession(appID, owner.ID, account.SessionConfig{TokenTTL: time.Hour, RefreshTokenTTL: time.Hour})
				require.NoError(t, err)
				sess.ClientID, sess.Scopes = clientID, scopes
				if jwtTokens {
					sess.Token, err = jwtFmt.GenerateAccessToken(tokenformat.TokenClaims{
						UserID: owner.ID.String(), AppID: appID.String(), SessionID: sess.ID.String(),
						ClientID: clientID, Scopes: scopes, IssuedAt: time.Now(), ExpiresAt: sess.ExpiresAt,
					})
					require.NoError(t, err)
				}
				require.NoError(t, eng.Store().CreateSession(ctx, sess))
				return sess.Token
			}
			key := &apikey.APIKey{
				ID: id.NewAPIKeyID(), AppID: appID, UserID: owner.ID, Name: "owner's key", KeyHash: "hash",
				KeyPrefix: "sk", CreatedAt: time.Now(), UpdatedAt: time.Now(),
			}
			require.NoError(t, eng.Store().CreateAPIKey(ctx, key))

			calls := 0
			call := func(token, method, path string) (int, string) {
				path = strings.ReplaceAll(path, ":keyId", key.ID.String())
				path = routeParam.ReplaceAllString(path, "x")
				q := "?purpose=p&policy_version=1&cursor=c&limit=1&status=active&app_id=" + appID.String() + "&tenant_id=" + owner.ID.String()
				body := `{"app_id":"` + appID.String() + `","tenant_id":"` + owner.ID.String() + `","name":"n","slug":"s","plan":"p",` +
					`"purpose":"p","policy_version":"1","user_code":"AAAA-BBBB","action":"approve","return_url":"https://x.test"}`
				req := httptest.NewRequestWithContext(ctx, method, path+q, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				// A new address each time, or the rate limits answer first.
				calls++
				req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1234", calls/250, calls%250+1)
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				return w.Code, w.Body.String()
			}
			refused := func(code int) bool { return code == http.StatusUnauthorized || code == http.StatusForbidden }

			var guarded []string
			for _, r := range router.Routes() {
				if code, _ := call("", r.Method, r.Path); refused(code) {
					guarded = append(guarded, r.Method+" "+r.Path)
				}
			}
			require.Greater(t, len(guarded), 100, "the API was not mounted")

			for _, route := range guarded {
				method, path, _ := strings.Cut(route, " ")
				code, body := call(mint("third-party", "openid"), method, path)
				if _, ok := oauthTokenRoutes[route]; !ok {
					assert.True(t, refused(code), "%s answered an OAuth client's token with %d: %.200s", route, code, body)
				}
			}
			for _, route := range guarded {
				if otherCredentialRoutes.MatchString(route) {
					continue
				}
				method, path, _ := strings.Cut(route, " ")
				code, body := call(mint(""), method, path)
				assert.False(t, refused(code), "%s refused the owner's own session with %d, so it shows nothing about the token: %.200s", route, code, body)
			}
		})
	}
}
