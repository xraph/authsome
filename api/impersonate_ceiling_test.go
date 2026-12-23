package api_test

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

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/api"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/rbac"
)

// An impersonation session evaluates as the target alone. Impersonating a user
// who holds more than the caller is therefore a way around the ceilings the
// role routes put on a grant, so the same ceilings apply here.

// impersonationFixture serves the API behind the engine's own auth middleware,
// so every request is authorized by a real session token.
type impersonationFixture struct {
	eng      *authsome.Engine
	h        http.Handler
	platform id.AppID
	tenant   id.AppID
}

type impersonationUser struct {
	id    id.UserID
	appID id.AppID
	token string
}

func newImpersonationFixture(t *testing.T) *impersonationFixture {
	t.Helper()
	eng := secutil.NewTestEngine(t, authsome.WithBootstrap())
	secutil.RelaxAuthDefaults(t, eng)

	tenant := &app.App{Name: "Tenant", Slug: "tenant"}
	require.NoError(t, eng.CreateApp(context.Background(), tenant))

	root := forge.NewRouter()
	root.UseGlobal(eng.AuthMiddleware())
	require.NoError(t, api.New(eng, root).RegisterRoutes(root))
	return &impersonationFixture{eng: eng, h: root.Handler(), platform: eng.PlatformAppID(), tenant: tenant.ID}
}

// signUp registers a user, who gets the app's default role, and grants the
// named roles on top.
func (f *impersonationFixture) signUp(t *testing.T, appID id.AppID, email string, roles ...string) impersonationUser {
	t.Helper()
	u, sess, err := f.eng.SignUp(context.Background(), &account.SignUpRequest{
		AppID: appID, Email: email, Password: "SecureP@ss123", FirstName: "Test",
	})
	require.NoError(t, err)
	for _, slug := range roles {
		f.grant(t, appID, u.ID, slug)
	}
	return impersonationUser{id: u.ID, appID: appID, token: sess.Token}
}

func (f *impersonationFixture) grant(t *testing.T, appID id.AppID, userID id.UserID, slug string) {
	t.Helper()
	ctx := context.Background()
	role, err := f.eng.GetRoleBySlug(ctx, appID, slug)
	require.NoError(t, err)
	require.NoError(t, f.eng.AssignUserRole(ctx, appID, &rbac.UserRole{UserID: userID.String(), RoleID: role.ID}))
}

func (f *impersonationFixture) customRole(t *testing.T, appID id.AppID, slug, action, resource string) {
	t.Helper()
	ctx := context.Background()
	role := &rbac.Role{AppID: appID.String(), Name: slug, Slug: slug}
	require.NoError(t, f.eng.CreateRole(ctx, role))
	require.NoError(t, f.eng.AddPermission(ctx, appID, &rbac.Permission{RoleID: role.ID, Action: action, Resource: resource}))
}

func (f *impersonationFixture) do(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

// impersonate returns the token of the session it was given, empty when the
// request was refused.
func (f *impersonationFixture) impersonate(t *testing.T, as, target impersonationUser) (token string, rec *httptest.ResponseRecorder) {
	t.Helper()
	rec = f.do(t, as.token, http.MethodPost, "/v1/admin/impersonate/"+target.id.String(), nil)
	if rec.Code != http.StatusOK {
		return "", rec
	}
	var resp struct {
		SessionToken string `json:"session_token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.SessionToken)
	return resp.SessionToken, rec
}

// assertNoImpersonation checks that nothing of a refused attempt is left.
func (f *impersonationFixture) assertNoImpersonation(t *testing.T, admin, target impersonationUser) {
	t.Helper()
	ctx := context.Background()
	sessions, err := f.eng.ListSessions(ctx, target.id)
	require.NoError(t, err)
	for _, s := range sessions {
		assert.True(t, s.ImpersonatedBy().IsNil(), "a refused impersonation left a session behind")
	}
	actor := principal.UserRef(admin.id)
	grants, err := f.eng.PrincipalStore().ListDelegations(ctx, &principal.DelegationQuery{
		AppID: target.appID, Actor: &actor,
	})
	require.NoError(t, err)
	assert.Empty(t, grants, "a refused impersonation left a grant behind")
}

// The route that hands out platform ownership is closed to a platform admin.
// Impersonating the owner must not open it.
func TestImpersonate_PlatformAdminCannotBecomePlatformOwner(t *testing.T) {
	for _, slug := range []string{rbac.AppAdminSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug} {
		t.Run(slug, func(t *testing.T) {
			f := newImpersonationFixture(t)
			admin := f.signUp(t, f.platform, "admin@example.com", slug)
			owner := f.signUp(t, f.platform, "owner@example.com", rbac.PlatformOwnerSlug)
			grant := map[string]any{"user_id": admin.id.String()}

			direct := f.do(t, admin.token, http.MethodPost, "/v1/admin/platform/owners", grant)
			require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

			token, rec := f.impersonate(t, admin, owner)
			assert.Equal(t, http.StatusForbidden, rec.Code, "impersonated a platform owner")
			if token != "" {
				used := f.do(t, token, http.MethodPost, "/v1/admin/platform/owners", grant)
				t.Logf("grant with the impersonation session: %d %s", used.Code, used.Body.String())
			}

			roles, err := f.eng.ListUserRolesInApp(context.Background(), f.platform, admin.id)
			require.NoError(t, err)
			for _, r := range roles {
				assert.NotEqual(t, rbac.PlatformOwnerSlug, r.Slug, "%s made themselves platform owner", slug)
			}
			f.assertNoImpersonation(t, admin, owner)
		})
	}
}

// Settings belong to an app's owner, not to its admins.
func TestImpersonate_TenantAdminCannotActAsTheOwner(t *testing.T) {
	f := newImpersonationFixture(t)
	admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	owner := f.signUp(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)
	const settings = "/v1/admin/settings/definitions/auth"

	direct := f.do(t, admin.token, http.MethodGet, settings, nil)
	require.Equal(t, http.StatusForbidden, direct.Code, "body=%s", direct.Body.String())

	token, rec := f.impersonate(t, admin, owner)
	assert.Equal(t, http.StatusForbidden, rec.Code, "impersonated the owner")
	if token != "" {
		used := f.do(t, token, http.MethodGet, settings, nil)
		assert.NotEqual(t, http.StatusOK, used.Code, "the impersonation session read the owner's settings")
	}
	f.assertNoImpersonation(t, admin, owner)
}

func TestImpersonate_CeilingFollowsWhatTheTargetHolds(t *testing.T) {
	f := newImpersonationFixture(t)
	f.customRole(t, f.tenant, "support", "manage", "user")
	f.customRole(t, f.tenant, "publisher", "publish", "article")

	as := map[string]impersonationUser{
		"tenant user":       f.signUp(t, f.tenant, "user@example.com"),
		"other tenant user": f.signUp(t, f.tenant, "other-user@example.com"),
		"platform app user": f.signUp(t, f.platform, "user@example.com"),
	}
	for _, slug := range []string{rbac.AppAdminSlug, rbac.AppOwnerSlug, "support", "publisher"} {
		as["tenant "+slug] = f.signUp(t, f.tenant, slug+"@example.com", slug)
		as["other tenant "+slug] = f.signUp(t, f.tenant, "other-"+slug+"@example.com", slug)
	}
	for _, slug := range []string{rbac.AppAdminSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug, rbac.PlatformOwnerSlug} {
		as["platform app "+slug] = f.signUp(t, f.platform, slug+"@example.com", slug)
		as["other platform app "+slug] = f.signUp(t, f.platform, "other-"+slug+"@example.com", slug)
	}
	// Roles on the platform app count whatever app the user signs in to.
	staff := f.signUp(t, f.tenant, "staff@example.com")
	f.grant(t, f.platform, staff.id, rbac.PlatformOwnerSlug)
	as["tenant user who is a platform owner"] = staff

	for _, tc := range []struct {
		caller, target string
		want           int
	}{
		// Support work: anyone with manage/user reaches ordinary users.
		{"tenant support", "tenant user", http.StatusOK},
		{"tenant admin", "tenant user", http.StatusOK},
		{"tenant owner", "tenant user", http.StatusOK},
		{"platform app admin", "platform app user", http.StatusOK},
		{"platform app platform-admin", "platform app user", http.StatusOK},

		// Peers and everyone below.
		{"tenant support", "other tenant support", http.StatusOK},
		{"tenant admin", "other tenant admin", http.StatusOK},
		{"tenant admin", "tenant support", http.StatusOK},
		{"tenant owner", "tenant admin", http.StatusOK},
		{"tenant owner", "other tenant owner", http.StatusOK},
		{"platform app platform-admin", "platform app admin", http.StatusOK},
		{"platform app platform-owner", "platform app platform-admin", http.StatusOK},
		{"platform app platform-owner", "platform app owner", http.StatusOK},
		{"platform app platform-owner", "other platform app platform-owner", http.StatusOK},

		// Nobody above.
		{"tenant support", "tenant admin", http.StatusForbidden},
		{"tenant support", "tenant owner", http.StatusForbidden},
		{"platform app admin", "platform app platform-admin", http.StatusForbidden},
		{"platform app owner", "platform app platform-admin", http.StatusForbidden},
		{"platform app platform-admin", "platform app owner", http.StatusForbidden},
		{"tenant owner", "tenant user who is a platform owner", http.StatusForbidden},

		// Custom roles are compared by what they confer.
		{"tenant admin", "tenant publisher", http.StatusForbidden},

		// Without manage/user nothing changes.
		{"tenant user", "other tenant user", http.StatusForbidden},
	} {
		t.Run(tc.caller+" as "+tc.target, func(t *testing.T) {
			token, rec := f.impersonate(t, as[tc.caller], as[tc.target])
			require.Equal(t, tc.want, rec.Code, "body=%s", rec.Body.String())
			if token == "" {
				return
			}
			me := f.do(t, token, http.MethodGet, "/v1/me", nil)
			require.Equal(t, http.StatusOK, me.Code, "body=%s", me.Body.String())
			assert.Contains(t, me.Body.String(), as[tc.target].id.String())
		})
	}
}
