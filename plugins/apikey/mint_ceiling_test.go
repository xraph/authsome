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
	log "github.com/xraph/go-utils/log"

	"github.com/xraph/authsome/api"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	apikeyPlugin "github.com/xraph/authsome/plugins/apikey"
	"github.com/xraph/authsome/rbac"
	memoryStore "github.com/xraph/authsome/store/memory"
	"github.com/xraph/authsome/user"
)

// A key signs its requests in as its owner. Minting one for a user who holds
// more than the caller is therefore a way around the ceilings the role routes
// put on a grant, so the same ceilings apply here.

// newMintFixture is an appScopeFixture with the core routes mounted too, so a
// test can spend a minted key on them.
func newMintFixture(t *testing.T) *appScopeFixture {
	t.Helper()
	f := newAppScopeFixture(t)
	root := forge.NewRouter()
	root.UseGlobal(f.eng.AuthMiddleware())
	p, ok := f.eng.Plugin("apikey").(*apikeyPlugin.Plugin)
	require.True(t, ok)
	require.NoError(t, p.RegisterRoutes(root))
	require.NoError(t, api.New(f.eng, root).RegisterRoutes(root))
	f.h = root.Handler()
	return f
}

// mintFor asks for a key bound to owner and returns the secret, empty when the
// request was refused.
func (f *appScopeFixture) mintFor(t *testing.T, as, owner keyCaller) (secret string, rec *httptest.ResponseRecorder) {
	t.Helper()
	rec = f.do(t, as, http.MethodPost, "/v1/keys", map[string]any{
		"name": "k", "app_id": owner.appID.String(), "user_id": owner.id.String(),
	})
	if rec.Code != http.StatusCreated {
		return "", rec
	}
	var resp apikeyPlugin.CreateKeyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Key, rec
}

// withKey sends a request authenticated by an API key.
func (f *appScopeFixture) withKey(t *testing.T, appID id.AppID, secret, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-App-ID", appID.String())
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func (f *appScopeFixture) customRole(t *testing.T, appID id.AppID, slug string, perms ...rbac.Permission) {
	t.Helper()
	ctx := context.Background()
	role := &rbac.Role{AppID: appID.String(), Name: slug, Slug: slug}
	require.NoError(t, f.eng.CreateRole(ctx, role))
	for i := range perms {
		perms[i].RoleID = role.ID
		require.NoError(t, f.eng.AddPermission(ctx, appID, &perms[i]))
	}
}

func (f *appScopeFixture) holds(t *testing.T, u keyCaller, slug string) bool {
	t.Helper()
	roles, err := f.eng.ListUserRolesInApp(context.Background(), u.appID, u.id)
	require.NoError(t, err)
	for _, r := range roles {
		if r.Slug == slug {
			return true
		}
	}
	return false
}

// The route that hands out platform ownership is closed to a platform admin.
// Going through the owner's key must not open it.
func TestCreateKey_PlatformAdminCannotBecomePlatformOwner(t *testing.T) {
	for _, slug := range []string{rbac.AppAdminSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug} {
		t.Run(slug, func(t *testing.T) {
			f := newMintFixture(t)
			admin := f.signUp(t, f.platform, "admin@example.com", slug)
			owner := f.signUp(t, f.platform, "owner@example.com", rbac.PlatformOwnerSlug)
			grant := map[string]any{"user_id": admin.id.String()}

			direct := f.do(t, admin, http.MethodPost, "/v1/admin/platform/owners", grant)
			require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

			secret, rec := f.mintFor(t, admin, owner)
			assert.Equal(t, http.StatusForbidden, rec.Code, "minted a key for a platform owner")
			if secret != "" {
				used := f.withKey(t, f.platform, secret, http.MethodPost, "/v1/admin/platform/owners", grant)
				t.Logf("grant with the minted key: %d %s", used.Code, used.Body.String())
			}
			assert.False(t, f.holds(t, admin, rbac.PlatformOwnerSlug), "%s made themselves platform owner", slug)
		})
	}
}

// Settings belong to an app's owner, not to its admins.
func TestCreateKey_TenantAdminCannotActAsTheOwner(t *testing.T) {
	f := newMintFixture(t)
	admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	owner := f.signUp(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)
	const settings = "/v1/admin/settings/definitions/auth"

	direct := f.do(t, admin, http.MethodGet, settings, nil)
	require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

	secret, rec := f.mintFor(t, admin, owner)
	assert.Equal(t, http.StatusForbidden, rec.Code, "minted a key for the owner")
	if secret != "" {
		used := f.withKey(t, f.tenant, secret, http.MethodGet, settings, nil)
		t.Logf("settings with the minted key: %d %.120s", used.Code, used.Body.String())
		assert.NotEqual(t, http.StatusOK, used.Code, "the minted key read the owner's settings")
	}

	keys, err := f.eng.APIKeyStore().ListAPIKeysByUser(context.Background(), f.tenant, owner.id)
	require.NoError(t, err)
	assert.Empty(t, keys, "a refused mint must leave no key behind")
}

func TestCreateKey_CeilingFollowsWhatTheOwnerHolds(t *testing.T) {
	f := newMintFixture(t)
	f.customRole(t, f.tenant, "key-manager", rbac.Permission{Action: "manage", Resource: "apikey"})
	f.customRole(t, f.tenant, "publisher", rbac.Permission{Action: "publish", Resource: "article"})

	// A tenant may name a role of its own after a platform role.
	f.customRole(t, f.tenant, rbac.PlatformOwnerSlug)

	// Every sign-up already holds the app's default role.
	as := map[string]keyCaller{
		"tenant user":       f.signUp(t, f.tenant, "user@example.com"),
		"other tenant user": f.signUp(t, f.tenant, "other-user@example.com"),
	}
	for _, slug := range []string{rbac.AppAdminSlug, rbac.AppOwnerSlug, "key-manager", "publisher", rbac.PlatformOwnerSlug} {
		as["tenant "+slug] = f.signUp(t, f.tenant, slug+"@example.com", slug)
		as["other tenant "+slug] = f.signUp(t, f.tenant, "other-"+slug+"@example.com", slug)
	}
	for _, slug := range []string{rbac.AppAdminSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug, rbac.PlatformOwnerSlug} {
		as["platform app "+slug] = f.signUp(t, f.platform, slug+"@example.com", slug)
		as["other platform app "+slug] = f.signUp(t, f.platform, "other-"+slug+"@example.com", slug)
	}

	for _, tc := range []struct {
		caller, owner string
		want          int
	}{
		// An owner mints for anyone in the app who holds no more than they do.
		{"tenant owner", "tenant user", http.StatusCreated},
		{"tenant owner", "tenant admin", http.StatusCreated},
		{"tenant owner", "other tenant owner", http.StatusCreated},
		{"platform app platform-owner", "platform app platform-admin", http.StatusCreated},
		{"platform app platform-owner", "platform app owner", http.StatusCreated},
		{"platform app platform-owner", "other platform app platform-owner", http.StatusCreated},

		// An admin reaches their peers and everyone below.
		{"tenant admin", "tenant user", http.StatusCreated},
		{"tenant admin", "other tenant admin", http.StatusCreated},
		{"platform app platform-admin", "platform app admin", http.StatusCreated},
		{"platform app platform-admin", "other platform app platform-admin", http.StatusCreated},

		// The platform roles reach every tenant; the app's own do not.
		{"platform app admin", "platform app platform-admin", http.StatusForbidden},
		{"platform app owner", "platform app platform-admin", http.StatusForbidden},
		{"platform app platform-admin", "platform app owner", http.StatusForbidden},

		// Custom roles are compared by what they confer.
		{"tenant key-manager", "tenant admin", http.StatusForbidden},
		{"tenant key-manager", "other tenant key-manager", http.StatusCreated},
		{"tenant admin", "tenant publisher", http.StatusForbidden},

		// In a tenant that name is worth what the tenant's owner is.
		{"tenant admin", "tenant platform-owner", http.StatusForbidden},
		{"tenant owner", "tenant platform-owner", http.StatusCreated},

		// Without manage/apikey nothing changes.
		{"tenant user", "other tenant user", http.StatusForbidden},

		// Everyone may mint for themselves.
		{"tenant user", "tenant user", http.StatusCreated},
		{"tenant admin", "tenant admin", http.StatusCreated},
		{"tenant owner", "tenant owner", http.StatusCreated},
		{"platform app platform-owner", "platform app platform-owner", http.StatusCreated},
	} {
		t.Run(tc.caller+" for "+tc.owner, func(t *testing.T) {
			_, rec := f.mintFor(t, as[tc.caller], as[tc.owner])
			assert.Equal(t, tc.want, rec.Code, "body=%s", rec.Body.String())
		})
	}
}

// The platform-owner checks look a user up on the platform app whatever app
// they signed in to, so a platform role held by a tenant user counts as well.
func TestCreateKey_CountsPlatformRolesOfATenantUser(t *testing.T) {
	f := newMintFixture(t)
	owner := f.signUp(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)
	staff := f.signUp(t, f.tenant, "staff@example.com")
	role, err := f.eng.GetRoleBySlug(context.Background(), f.platform, rbac.PlatformOwnerSlug)
	require.NoError(t, err)
	require.NoError(t, f.eng.AssignUserRole(context.Background(), f.platform,
		&rbac.UserRole{UserID: staff.id.String(), RoleID: role.ID}))

	_, rec := f.mintFor(t, owner, staff)
	assert.Equal(t, http.StatusForbidden, rec.Code, "body=%s", rec.Body.String())
}

// noActAsEngine knows a key admin and the users of one app, and cannot compare
// what two users hold.
type noActAsEngine struct {
	*mockEngine
	appID id.AppID
}

func (e *noActAsEngine) HasPermission(context.Context, id.UserID, string, string) (bool, error) {
	return true, nil
}

func (e *noActAsEngine) GetUser(_ context.Context, uid id.UserID) (*user.User, error) {
	return &user.User{ID: uid, AppID: e.appID}, nil
}

func TestCreateKey_RefusesWhenTheEngineCannotCompare(t *testing.T) {
	eng := &noActAsEngine{mockEngine: &mockEngine{logger: log.NewNoopLogger(), store: memoryStore.New()}, appID: id.NewAppID()}
	p := apikeyPlugin.New()
	require.NoError(t, p.OnInit(context.Background(), eng))
	mux := forge.NewRouter()
	require.NoError(t, p.RegisterRoutes(mux))

	raw, err := json.Marshal(map[string]any{"name": "k", "app_id": eng.appID.String(), "user_id": id.NewUserID().String()})
	require.NoError(t, err)
	ctx := middleware.WithAppID(authedCtx(id.NewUserID()), eng.appID)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/keys", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code, "body=%s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "holds more than you do")
}
