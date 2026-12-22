package apikey_test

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
	"github.com/xraph/keysmith"
	ksmemory "github.com/xraph/keysmith/store/memory"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	apikeyPlugin "github.com/xraph/authsome/plugins/apikey"
	"github.com/xraph/authsome/rbac"
)

// manage/apikey is evaluated in the caller's own app, so it must not reach
// another app's keys or users. These tests run the engine's own auth
// middleware in front of the routes with real session tokens, because that is
// where a check tying the request to the session's app would have to be.

type appScopeFixture struct {
	eng      *authsome.Engine
	h        http.Handler
	platform id.AppID
	tenant   id.AppID
}

type keyCaller struct {
	id    id.UserID
	appID id.AppID
	token string
}

func forEachKeyStore(t *testing.T, fn func(t *testing.T, f *appScopeFixture)) {
	t.Helper()
	t.Run("default store", func(t *testing.T) { fn(t, newAppScopeFixture(t)) })
	t.Run("keysmith", func(t *testing.T) {
		ks, err := keysmith.NewEngine(keysmith.WithStore(ksmemory.New()))
		require.NoError(t, err)
		fn(t, newAppScopeFixture(t, authsome.WithKeysmith(ks)))
	})
}

func newAppScopeFixture(t *testing.T, opts ...authsome.Option) *appScopeFixture {
	t.Helper()
	p := apikeyPlugin.New()
	eng := secutil.NewTestEngine(t, append(opts, authsome.WithBootstrap(), authsome.WithPlugin(p))...)
	secutil.RelaxAuthDefaults(t, eng)

	tenant := &app.App{Name: "Tenant", Slug: "tenant"}
	require.NoError(t, eng.CreateApp(context.Background(), tenant))

	root := forge.NewRouter()
	root.UseGlobal(eng.AuthMiddleware())
	require.NoError(t, p.RegisterRoutes(root))
	return &appScopeFixture{eng: eng, h: root.Handler(), platform: eng.PlatformAppID(), tenant: tenant.ID}
}

// signUp registers a user in appID and grants it the named roles there.
func (f *appScopeFixture) signUp(t *testing.T, appID id.AppID, email string, roles ...string) keyCaller {
	t.Helper()
	ctx := context.Background()
	u, sess, err := f.eng.SignUp(ctx, &account.SignUpRequest{
		AppID: appID, Email: email, Password: "SecureP@ss123", FirstName: "Test",
	})
	require.NoError(t, err)
	for _, slug := range roles {
		role, roleErr := f.eng.GetRoleBySlug(ctx, appID, slug)
		require.NoError(t, roleErr)
		require.NoError(t, f.eng.AssignUserRole(ctx, appID, &rbac.UserRole{UserID: u.ID.String(), RoleID: role.ID}))
	}
	return keyCaller{id: u.ID, appID: appID, token: sess.Token}
}

func (f *appScopeFixture) do(t *testing.T, as keyCaller, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+as.token)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// mint creates a key through the API as its owner and returns its ID.
func (f *appScopeFixture) mint(t *testing.T, as keyCaller) id.APIKeyID {
	t.Helper()
	rec := f.do(t, as, http.MethodPost, "/v1/keys", map[string]any{"name": "own", "app_id": as.appID.String()})
	require.Equal(t, http.StatusCreated, rec.Code, "body=%s", rec.Body.String())
	var resp apikeyPlugin.CreateKeyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	keyID, err := id.ParseAPIKeyID(resp.ID)
	require.NoError(t, err)
	return keyID
}

func (f *appScopeFixture) revoked(t *testing.T, keyID id.APIKeyID) bool {
	t.Helper()
	k, err := f.eng.APIKeyStore().GetAPIKey(context.Background(), keyID)
	require.NoError(t, err)
	return k.Revoked
}

// adminsAndVictims pairs a key admin with a user of an app that is not the
// admin's. The platform admin is included on purpose: every other REST admin
// route pins a platform operator to the platform app, and acting in a tenant
// goes through the dashboard's app switcher.
func adminsAndVictims(t *testing.T, f *appScopeFixture) map[string][2]keyCaller {
	t.Helper()
	return map[string][2]keyCaller{
		"tenant admin": {
			f.signUp(t, f.tenant, "tenant-admin@example.com", rbac.AppAdminSlug),
			f.signUp(t, f.platform, "platform-victim@example.com"),
		},
		"platform admin": {
			f.signUp(t, f.platform, "platform-admin@example.com", rbac.PlatformAdminSlug),
			f.signUp(t, f.tenant, "tenant-victim@example.com"),
		},
	}
}

func TestRevokeKey_AdminStaysInTheirApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, f *appScopeFixture) {
		for name, pair := range adminsAndVictims(t, f) {
			admin, victim := pair[0], pair[1]
			key := f.mint(t, victim)

			foreign := f.do(t, admin, http.MethodDelete, "/v1/keys/"+key.String(), nil)
			missing := f.do(t, admin, http.MethodDelete, "/v1/keys/"+id.NewAPIKeyID().String(), nil)
			assert.False(t, f.revoked(t, key), "%s revoked another app's key", name)
			assert.Equal(t, http.StatusNotFound, foreign.Code, "%s: body=%s", name, foreign.Body.String())
			assert.Equal(t, missing.Code, foreign.Code, name)
			assert.Equal(t, missing.Body.String(), foreign.Body.String(), "%s: the answers must not differ", name)
		}
	})
}

func TestRevokeKey_AdminMayRevokeInTheirApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, f *appScopeFixture) {
		admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
		key := f.mint(t, f.signUp(t, f.tenant, "colleague@example.com"))

		rec := f.do(t, admin, http.MethodDelete, "/v1/keys/"+key.String(), nil)
		assert.Equal(t, http.StatusNoContent, rec.Code, "body=%s", rec.Body.String())
		assert.True(t, f.revoked(t, key))
	})
}

func TestListKeys_AdminStaysInTheirApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, f *appScopeFixture) {
		for name, pair := range adminsAndVictims(t, f) {
			admin, victim := pair[0], pair[1]
			f.mint(t, victim)
			own := f.mint(t, admin)

			for _, path := range []string{
				"/v1/keys?app_id=" + victim.appID.String(),
				"/v1/keys?app_id=" + victim.appID.String() + "&user_id=" + victim.id.String(),
			} {
				rec := f.do(t, admin, http.MethodGet, path, nil)
				assert.Equal(t, http.StatusForbidden, rec.Code, "%s listed another app's keys: body=%s", name, rec.Body.String())
			}

			rec := f.do(t, admin, http.MethodGet, "/v1/keys?app_id="+admin.appID.String(), nil)
			assert.Equal(t, http.StatusOK, rec.Code, "%s: body=%s", name, rec.Body.String())
			assert.Contains(t, rec.Body.String(), own.String(), "%s lists their own app", name)
		}
	})
}

// A key signs its requests in as its owner, so minting one for another app's
// user is a way into that app.
func TestCreateKey_AdminStaysInTheirApp(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, f *appScopeFixture) {
		for name, pair := range adminsAndVictims(t, f) {
			admin, victim := pair[0], pair[1]

			mint := func(appID id.AppID, owner id.UserID) *httptest.ResponseRecorder {
				return f.do(t, admin, http.MethodPost, "/v1/keys", map[string]any{
					"name": "k", "app_id": appID.String(), "user_id": owner.String(),
				})
			}

			for _, appID := range []id.AppID{victim.appID, admin.appID} {
				foreign, missing := mint(appID, victim.id), mint(appID, id.NewUserID())
				assert.Equal(t, http.StatusNotFound, foreign.Code, "%s asked for a key for another app's user", name)
				assert.Equal(t, missing.Code, foreign.Code, name)
				assert.Equal(t, missing.Body.String(), foreign.Body.String(), "%s: the answers must not differ", name)
			}

			keys, err := f.eng.APIKeyStore().ListAPIKeysByUser(context.Background(), victim.appID, victim.id)
			require.NoError(t, err)
			assert.Empty(t, keys, "%s minted a key for another app's user", name)
		}
	})
}

func TestCreateKey_AdminMayMintForTheirAppsUser(t *testing.T) {
	forEachKeyStore(t, func(t *testing.T, f *appScopeFixture) {
		admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
		colleague := f.signUp(t, f.tenant, "colleague@example.com")

		rec := f.do(t, admin, http.MethodPost, "/v1/keys", map[string]any{
			"name": "k", "app_id": f.tenant.String(), "user_id": colleague.id.String(),
		})
		assert.Equal(t, http.StatusCreated, rec.Code)
	})
}
