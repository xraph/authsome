package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/forge"
	dashauth "github.com/xraph/forge/extensions/dashboard/auth"
	dashcontract "github.com/xraph/forge/extensions/dashboard/contract"
	"github.com/xraph/forge/extensions/dashboard/contract/dispatcher"
	"github.com/xraph/forge/extensions/dashboard/contract/transport"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/api"
	"github.com/xraph/authsome/app"
	authcontract "github.com/xraph/authsome/extension/contract"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/plugins/apikey"
	apikeycontract "github.com/xraph/authsome/plugins/apikey/contract"
	"github.com/xraph/authsome/rbac"
)

// apikeys.create binds a key to any user of the active app, and the key signs
// in as that user. These tests send the intent the way the dashboard does:
// the auth checker resolves the session, forge's transport checks the
// predicate, the handler runs, and a minted key is then spent on the API.

type keyMintFixture struct {
	*identityFixture
	dash http.Handler
	api  http.Handler
}

func newKeyMintFixture(t *testing.T) *keyMintFixture {
	t.Helper()
	p := apikey.New()
	eng := secutil.NewTestEngine(t, authsome.WithBootstrap(), authsome.WithPlugin(p))
	secutil.RelaxAuthDefaults(t, eng)
	tenant := &app.App{Name: "Tenant", Slug: "tenant"}
	require.NoError(t, eng.CreateApp(context.Background(), tenant))

	reg, wreg := dashcontract.NewRegistry(), dashcontract.NewWardenRegistry()
	d := dispatcher.New(dispatcher.NoopMetricsEmitter{})
	require.NoError(t, apikeycontract.Register(d, reg, wreg, apikeycontract.Deps{Engine: eng}))

	root := forge.NewRouter()
	root.UseGlobal(eng.AuthMiddleware())
	require.NoError(t, api.New(eng, root).RegisterRoutes(root))

	return &keyMintFixture{
		identityFixture: &identityFixture{
			eng: eng,
			checker: &authChecker{
				engine: eng,
				scopes: dashboardScopes{contributors: func() []string { return []string{"apikey"} }},
			},
			platform: eng.PlatformAppID(),
			tenant:   tenant.ID,
		},
		dash: transport.NewHandler(reg, wreg, d, nil),
		api:  root.Handler(),
	}
}

type keyMintUser struct {
	id    id.UserID
	token string
}

func (f *keyMintFixture) user(t *testing.T, appID id.AppID, email string, roles ...string) keyMintUser {
	t.Helper()
	uid, token := f.signUp(t, appID, email)
	for _, slug := range roles {
		f.grant(t, appID, uid, slug)
	}
	return keyMintUser{id: uid, token: token}
}

// mint sends apikeys.create for owner with the dashboard switched to appID.
// The secret is empty when the intent was refused.
func (f *keyMintFixture) mint(t *testing.T, as keyMintUser, appID id.AppID, owner id.UserID) (string, *dashcontract.Error) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"name": "k", "userId": owner.String()})
	require.NoError(t, err)
	body, err := json.Marshal(dashcontract.Request{
		Envelope: "v1", Kind: dashcontract.KindCommand, Contributor: "apikey",
		Intent: "apikeys.create", IntentVersion: 1, CSRF: "csrf",
		IdempotencyKey: id.NewSessionID().String(), Payload: payload,
	})
	require.NoError(t, err)

	info := f.check(t, as.token, map[string]string{authcontract.AppSwitcherCookie: appID.String()})
	require.Equal(t, appID.String(), info.Claims["app_id"], "the operator should be acting in this app")
	req := httptest.NewRequestWithContext(dashauth.WithUser(context.Background(), info),
		http.MethodPost, "/api/dashboard/v1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.dash.ServeHTTP(rec, req)

	var wire struct {
		Data  apikeycontract.CreateAPIKeyResponse `json:"data"`
		Error *dashcontract.Error                 `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &wire), "body: %s", rec.Body.String())
	require.True(t, wire.Error != nil || wire.Data.Secret != "", "body: %s", rec.Body.String())
	return wire.Data.Secret, wire.Error
}

func (f *keyMintFixture) spend(t *testing.T, appID id.AppID, bearer, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("X-App-ID", appID.String())
	rec := httptest.NewRecorder()
	f.api.ServeHTTP(rec, req)
	return rec
}

func TestDashboardKeyMint_PlatformAdminCannotBecomePlatformOwner(t *testing.T) {
	for _, slug := range []string{rbac.AppAdminSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug} {
		t.Run(slug, func(t *testing.T) {
			f := newKeyMintFixture(t)
			admin := f.user(t, f.platform, "admin@example.com", slug)
			owner := f.user(t, f.platform, "owner@example.com", rbac.PlatformOwnerSlug)
			grant := map[string]any{"user_id": admin.id.String()}

			direct := f.spend(t, f.platform, admin.token, http.MethodPost, "/v1/admin/platform/owners", grant)
			require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

			secret, refusal := f.mint(t, admin, f.platform, owner.id)
			if assert.NotNil(t, refusal, "minted a key for a platform owner") {
				assert.Equal(t, dashcontract.CodePermissionDenied, refusal.Code)
			}
			if secret != "" {
				used := f.spend(t, f.platform, secret, http.MethodPost, "/v1/admin/platform/owners", grant)
				t.Logf("grant with the minted key: %d %s", used.Code, used.Body.String())
			}
			assert.NotContains(t, f.check(t, admin.token, nil).Roles, rbac.PlatformOwnerSlug,
				"%s made themselves platform owner", slug)
		})
	}
}

func TestDashboardKeyMint_TenantAdminCannotActAsTheOwner(t *testing.T) {
	f := newKeyMintFixture(t)
	admin := f.user(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	owner := f.user(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)
	const settings = "/v1/admin/settings/definitions/auth"

	direct := f.spend(t, f.tenant, admin.token, http.MethodGet, settings, nil)
	require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

	secret, refusal := f.mint(t, admin, f.tenant, owner.id)
	if assert.NotNil(t, refusal, "minted a key for the owner") {
		assert.Equal(t, dashcontract.CodePermissionDenied, refusal.Code)
	}
	if secret != "" {
		used := f.spend(t, f.tenant, secret, http.MethodGet, settings, nil)
		assert.NotEqual(t, http.StatusOK, used.Code, "the minted key read the owner's settings")
	}

	keys, err := f.eng.APIKeyStore().ListAPIKeysByApp(context.Background(), f.tenant)
	require.NoError(t, err)
	assert.Empty(t, keys, "a refused mint must leave no key behind")
}

// A platform operator switched into a tenant holds no role there. What they
// hold on the platform app is what counts.
func TestDashboardKeyMint_Ceiling(t *testing.T) {
	f := newKeyMintFixture(t)
	users := map[string]keyMintUser{
		"tenant user":    f.user(t, f.tenant, "user@example.com"),
		"tenant admin":   f.user(t, f.tenant, "admin@example.com", rbac.AppAdminSlug),
		"tenant admin 2": f.user(t, f.tenant, "admin2@example.com", rbac.AppAdminSlug),
		"tenant owner":   f.user(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug),
		"tenant owner 2": f.user(t, f.tenant, "owner2@example.com", rbac.AppOwnerSlug),
		"platform-admin": f.user(t, f.platform, "padmin@example.com", rbac.PlatformAdminSlug),
		"platform-owner": f.user(t, f.platform, "powner@example.com", rbac.PlatformOwnerSlug),
	}

	for _, tc := range []struct {
		caller, owner string
		allowed       bool
	}{
		{"tenant owner", "tenant user", true},
		{"tenant owner", "tenant admin", true},
		{"tenant owner", "tenant owner 2", true},
		{"tenant admin", "tenant user", true},
		{"tenant admin", "tenant admin 2", true},
		{"tenant admin", "tenant admin", true},
		{"tenant owner", "tenant owner", true},

		{"platform-owner", "tenant owner", true},
		{"platform-owner", "tenant admin", true},
		{"platform-owner", "platform-owner", true},
		{"platform-admin", "tenant admin", true},
		{"platform-admin", "tenant user", true},
		{"platform-admin", "platform-admin", true},
		{"platform-admin", "tenant owner", false},
	} {
		t.Run(tc.caller+" for "+tc.owner, func(t *testing.T) {
			_, refusal := f.mint(t, users[tc.caller], f.tenant, users[tc.owner].id)
			if tc.allowed {
				assert.Nil(t, refusal)
				return
			}
			if assert.NotNil(t, refusal) {
				assert.Equal(t, dashcontract.CodePermissionDenied, refusal.Code)
			}
		})
	}
}
