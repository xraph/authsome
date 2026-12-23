package extension

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/xraph/forge"
	dashauth "github.com/xraph/forge/extensions/dashboard/auth"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/plugins/oauth2provider"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/serviceaccount"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/tokenformat"
)

// An OAuth client's token acts for its user within the scopes they agreed to,
// and none of those is running the dashboard. The API's auth middleware holds
// such a session back until a route asks for its scopes; the dashboard reads
// the session itself, so it has to refuse it itself.

const (
	oauthClientID     = "dash-third-party"
	oauthClientSecret = "dash-third-party-secret"
	oauthRedirectURI  = "https://third-party.example.com/callback"
)

// oauthDashboard is an accessFixture whose engine is also an OAuth provider
// with one registered client.
type oauthDashboard struct {
	*accessFixture
	mux http.Handler
}

// newOAuthDashboard issues JWT access tokens when jwtTokens is set, opaque
// ones otherwise.
func newOAuthDashboard(t *testing.T, jwtTokens bool) *oauthDashboard {
	t.Helper()
	ctx := context.Background()

	store := oauth2provider.NewMemoryStore()
	p := oauth2provider.New(oauth2provider.Config{Issuer: "https://auth.example.com", IDTokenSigningKey: signingKeyPEM(t)})
	p.SetOAuth2Store(store)
	opts := []authsome.Option{authsome.WithPlugin(p)}
	if jwtTokens {
		jwtFmt, err := tokenformat.NewJWT(tokenformat.JWTConfig{
			SigningMethod: jwt.SigningMethodHS256,
			SigningKey:    []byte("test-signing-key-0123456789abcdef"),
		})
		require.NoError(t, err)
		opts = append(opts, authsome.WithDefaultTokenFormat(jwtFmt))
	}
	f := newAccessFixture(t, opts...)

	hashed, err := bcrypt.GenerateFromPassword([]byte(oauthClientSecret), bcrypt.MinCost)
	require.NoError(t, err)
	require.NoError(t, store.CreateClient(ctx, &oauth2provider.OAuth2Client{
		ID: id.NewOAuth2ClientID(), AppID: f.platform, ClientID: oauthClientID, ClientSecret: string(hashed),
		Name: "Third Party", RedirectURIs: []string{oauthRedirectURI}, Scopes: []string{"openid"},
		GrantTypes: []string{"authorization_code", "refresh_token", "client_credentials"},
		FirstParty: true, // skips the consent page, which is not what is tested here
	}))
	mux := forge.NewRouter()
	require.NoError(t, p.RegisterRoutes(mux))

	return &oauthDashboard{accessFixture: f, mux: mux}
}

func signingKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// authorize signs the user in to the client for openid and nothing else.
func (d *oauthDashboard) authorize(t *testing.T, uid id.UserID) *oauth2provider.TokenResponse {
	t.Helper()
	q := url.Values{
		"response_type": {"code"}, "client_id": {oauthClientID},
		"redirect_uri": {oauthRedirectURI}, "scope": {"openid"},
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequestWithContext(middleware.WithUserID(context.Background(), uid),
		http.MethodGet, "/v1/oauth/authorize?"+q.Encode(), nil))
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	return d.redeem(t, map[string]string{
		"grant_type": "authorization_code", "code": loc.Query().Get("code"), "redirect_uri": oauthRedirectURI,
	})
}

func (d *oauthDashboard) redeem(t *testing.T, form map[string]string) *oauth2provider.TokenResponse {
	t.Helper()
	form["client_id"], form["client_secret"] = oauthClientID, oauthClientSecret
	body, err := json.Marshal(form)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/oauth/token", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp oauth2provider.TokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return &resp
}

// carriers are the ways a request can present a token to the dashboard.
var carriers = map[string]func(r *http.Request, token string){
	"cookie": func(r *http.Request, token string) {
		r.AddCookie(&http.Cookie{Name: dashboardCookieName, Value: token})
	},
	"authorization header": func(r *http.Request, token string) { r.Header.Set("Authorization", "Bearer "+token) },
}

// listUsers opens the dashboard with token and asks for the user list.
func (d *oauthDashboard) listUsers(t *testing.T, token string, carry func(*http.Request, string)) (*dashauth.UserInfo, answer) {
	t.Helper()
	body, err := json.Marshal(envelopeFor(t, d.reg, "users.list", obj{}))
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/dashboard/v1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	carry(req, token)
	info, err := d.checker.CheckAuth(req.Context(), req)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	d.h.ServeHTTP(w, req.WithContext(dashauth.WithUser(req.Context(), info)))
	return info, readAnswer(t, w)
}

func forEachTokenFormat(t *testing.T, fn func(t *testing.T, d *oauthDashboard)) {
	t.Helper()
	for name, jwtTokens := range map[string]bool{"opaque": false, "jwt": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fn(t, newOAuthDashboard(t, jwtTokens))
		})
	}
}

func TestDashboardAccess_OAuthClientTokenIsRefused(t *testing.T) {
	t.Parallel()
	forEachTokenFormat(t, func(t *testing.T, d *oauthDashboard) {
		owner := d.operator(t, d.platform, "owner@example.com", rbac.PlatformOwnerSlug)

		issued := d.authorize(t, owner.id)
		tokens := map[string]string{
			"refresh grant": d.redeem(t, map[string]string{
				"grant_type": "refresh_token", "refresh_token": issued.RefreshToken,
			}).AccessToken,
			"code grant": d.authorize(t, owner.id).AccessToken,
		}
		// Changing a user's roles restamps their live sessions, this one too.
		d.grant(t, d.platform, owner.id, rbac.AppAdminSlug)

		for grant, token := range tokens {
			for carrier, carry := range carriers {
				info, got := d.listUsers(t, token, carry)
				assert.Nil(t, info, "%s, %s: the client's token opened the dashboard as its user", grant, carrier)
				assert.False(t, got.ok(), "%s, %s: the client listed the users: %.200s", grant, carrier, got.body)
			}
		}
	})
}

// The other credentials that are not a person's own sign-in.
func TestDashboardAccess_OtherDelegatedCredentialsAreRefused(t *testing.T) {
	t.Parallel()
	forEachTokenFormat(t, func(t *testing.T, d *oauthDashboard) {
		ctx := context.Background()
		owner := d.operator(t, d.platform, "owner@example.com", rbac.PlatformOwnerSlug)

		stamp := func(sess *session.Session) string {
			sess.Roles = []string{rbac.PlatformOwnerSlug}
			require.NoError(t, d.eng.Store().CreateSession(ctx, sess))
			return sess.Token
		}
		newSession := func(uid id.UserID) *session.Session {
			sess, err := account.NewSession(d.platform, uid, account.SessionConfig{TokenTTL: time.Hour, RefreshTokenTTL: time.Hour})
			require.NoError(t, err)
			return sess
		}

		agent := newSession(owner.id)
		agent.PrincipalKind, agent.AgentID, agent.GrantID = session.PrincipalKindAgent, id.NewAgentID(), id.NewAgentGrantID()

		bot := &serviceaccount.ServiceAccount{
			ID: id.NewServiceAccountID(), AppID: d.platform, Name: "bot", Kind: principal.KindAgent,
			Active: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}
		require.NoError(t, d.eng.Store().CreateServiceAccount(ctx, bot))
		botRef, ownerRef := principal.Ref{Kind: principal.KindAgent, ID: bot.ID.String()}, principal.UserRef(owner.id)
		_, err := d.eng.GrantDelegation(ctx, d.platform, botRef, ownerRef, nil, ownerRef, nil)
		require.NoError(t, err)
		exchanged, err := d.eng.ExchangeToken(ctx, &authsome.ExchangeRequest{AppID: d.platform, Actor: botRef, RequestedSubject: ownerRef})
		require.NoError(t, err)

		env, err := d.eng.GetDefaultEnvironment(ctx, d.platform)
		require.NoError(t, err)
		svc, err := d.eng.CreateServiceAccountInEnvironment(ctx, d.platform, env.ID, "service", "", nil)
		require.NoError(t, err)
		_, serviceKey, err := d.eng.CreateServiceAccountAPIKey(ctx, svc.ID, "key", nil, nil)
		require.NoError(t, err)
		rawKey, keyHash, keyPrefix, err := apikey.GenerateKey()
		require.NoError(t, err)
		require.NoError(t, d.eng.Store().CreateAPIKey(ctx, &apikey.APIKey{
			ID: id.NewAPIKeyID(), AppID: d.platform, EnvID: env.ID, UserID: owner.id, Name: "owner's key",
			KeyHash: keyHash, KeyPrefix: keyPrefix, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}))
		service := newSession(id.Nil)
		service.PrincipalKind, service.ServiceAccountID = principal.KindService, svc.ID

		for name, token := range map[string]string{
			"agent":              stamp(agent),
			"token exchange":     exchanged.Token,
			"service key":        serviceKey,
			"owner's API key":    rawKey,
			"service session":    stamp(service),
			"client credentials": d.redeem(t, map[string]string{"grant_type": "client_credentials"}).AccessToken,
		} {
			for carrier, carry := range carriers {
				info, got := d.listUsers(t, token, carry)
				assert.Nil(t, info, "%s, %s", name, carrier)
				assert.False(t, got.ok(), "%s, %s: %.200s", name, carrier, got.body)
			}
		}
	})
}

func TestDashboardAccess_OwnSignInStillWorks(t *testing.T) {
	t.Parallel()
	forEachTokenFormat(t, func(t *testing.T, d *oauthDashboard) {
		ctx := context.Background()
		owner := d.operator(t, d.platform, "owner@example.com", rbac.PlatformOwnerSlug)
		admin := d.operator(t, d.platform, "admin@example.com", rbac.AppAdminSlug)

		_, signedIn, err := d.eng.SignIn(ctx, &account.SignInRequest{
			AppID: d.platform, Email: "admin@example.com", Password: "SecureP@ss123",
		})
		require.NoError(t, err)
		refreshed, err := d.eng.Refresh(ctx, signedIn.RefreshToken)
		require.NoError(t, err)

		for name, token := range map[string]string{
			"sign-up": admin.token,
			"refresh": refreshed.Token,
			"owner":   owner.token,
		} {
			for carrier, carry := range carriers {
				info, got := d.listUsers(t, token, carry)
				require.NotNil(t, info, "%s, %s", name, carrier)
				assert.True(t, got.ok(), "%s, %s: %.200s", name, carrier, got.body)
			}
		}

		// The admin having signed in to a client changes nothing for them.
		d.authorize(t, admin.id)
		_, got := d.listUsers(t, admin.token, carriers["cookie"])
		assert.True(t, got.ok(), "%.200s", got.body)
	})
}
