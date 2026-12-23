package authsome_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/session"
)

// The ceiling sits on the engine method, so a consumer that calls it from its
// own handler is covered as well as the REST route.

type impersonateCeiling struct {
	eng      *authsome.Engine
	platform id.AppID
	tenant   id.AppID
}

func newImpersonateCeiling(t *testing.T) *impersonateCeiling {
	t.Helper()
	eng := secutil.NewTestEngine(t, authsome.WithBootstrap())
	secutil.RelaxAuthDefaults(t, eng)
	tenant := &app.App{Name: "Tenant", Slug: "tenant"}
	require.NoError(t, eng.CreateApp(context.Background(), tenant))
	return &impersonateCeiling{eng: eng, platform: eng.PlatformAppID(), tenant: tenant.ID}
}

func (f *impersonateCeiling) signUp(t *testing.T, appID id.AppID, email string, roles ...string) id.UserID {
	t.Helper()
	u, _, err := f.eng.SignUp(context.Background(), &account.SignUpRequest{
		AppID: appID, Email: email, Password: "SecureP@ss123", FirstName: "Test",
	})
	require.NoError(t, err)
	for _, slug := range roles {
		f.grant(t, appID, u.ID, slug)
	}
	return u.ID
}

func (f *impersonateCeiling) grant(t *testing.T, appID id.AppID, userID id.UserID, slug string) {
	t.Helper()
	ctx := context.Background()
	role, err := f.eng.GetRoleBySlug(ctx, appID, slug)
	require.NoError(t, err)
	require.NoError(t, f.eng.AssignUserRole(ctx, appID, &rbac.UserRole{UserID: userID.String(), RoleID: role.ID}))
}

func TestImpersonateRefusesATargetWhoHoldsMore(t *testing.T) {
	f := newImpersonateCeiling(t)
	ctx := context.Background()
	admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	owner := f.signUp(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)

	_, sess, err := f.eng.Impersonate(ctx, admin, owner)
	require.Error(t, err)
	assert.ErrorIs(t, err, authsome.ErrImpersonationCeiling)
	assert.Nil(t, sess)

	sessions, err := f.eng.ListSessions(ctx, owner)
	require.NoError(t, err)
	for _, s := range sessions {
		assert.True(t, s.ImpersonatedBy().IsNil(), "a refused impersonation left a session behind")
	}
	actor := principal.UserRef(admin)
	grants, err := f.eng.PrincipalStore().ListDelegations(ctx, &principal.DelegationQuery{
		AppID: f.tenant, Actor: &actor,
	})
	require.NoError(t, err)
	assert.Empty(t, grants, "a refused impersonation left a grant behind")
}

// A platform operator who works on a tenant reaches its users and admins. The
// tenant's owner holds settings, which a platform admin does not.
func TestImpersonateFromThePlatformIntoATenant(t *testing.T) {
	f := newImpersonateCeiling(t)
	ctx := context.Background()
	user := f.signUp(t, f.tenant, "user@example.com")
	admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	owner := f.signUp(t, f.tenant, "owner@example.com", rbac.AppOwnerSlug)
	platformAdmin := f.signUp(t, f.platform, "platform-admin@example.com", rbac.PlatformAdminSlug)
	platformOwner := f.signUp(t, f.platform, "platform-owner@example.com", rbac.PlatformOwnerSlug)
	plainAdmin := f.signUp(t, f.platform, "plain-admin@example.com", rbac.AppAdminSlug)

	for _, tc := range []struct {
		name           string
		caller, target id.UserID
		allowed        bool
	}{
		{"platform admin as user", platformAdmin, user, true},
		{"platform admin as admin", platformAdmin, admin, true},
		{"platform admin as owner", platformAdmin, owner, false},
		{"platform owner as owner", platformOwner, owner, true},
		{"plain admin of the platform app as admin", plainAdmin, admin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := f.eng.Impersonate(ctx, tc.caller, tc.target)
			if tc.allowed {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, authsome.ErrImpersonationCeiling)
		})
	}
}

// A refresh hands out a new session token for the target, so it is held to the
// same ceiling. That also ends a session started before the ceiling existed.
func TestRefreshHoldsAnImpersonationSessionToTheCeiling(t *testing.T) {
	f := newImpersonateCeiling(t)
	ctx := context.Background()
	admin := f.signUp(t, f.tenant, "admin@example.com", rbac.AppAdminSlug)
	target := f.signUp(t, f.tenant, "target@example.com")

	_, sess, err := f.eng.Impersonate(ctx, admin, target)
	require.NoError(t, err)
	refreshToken := sess.RefreshToken

	refreshed, err := f.eng.Refresh(ctx, refreshToken)
	require.NoError(t, err, "a session within the ceiling still refreshes")
	assert.Equal(t, admin, refreshed.ImpersonatedBy())

	f.grant(t, f.tenant, target, rbac.AppOwnerSlug)

	_, err = f.eng.Refresh(ctx, refreshed.RefreshToken)
	assert.ErrorIs(t, err, account.ErrInvalidCredentials)
	_, err = f.eng.Store().GetSession(ctx, sess.ID)
	assert.Error(t, err, "the refused session must end")
}

// Only impersonation is held to it: a user's own session keeps refreshing
// whatever roles they gain.
func TestRefreshLeavesOrdinarySessionsAlone(t *testing.T) {
	f := newImpersonateCeiling(t)
	ctx := context.Background()
	u, sess, err := f.eng.SignUp(ctx, &account.SignUpRequest{
		AppID: f.tenant, Email: "user@example.com", Password: "SecureP@ss123", FirstName: "Test",
	})
	require.NoError(t, err)
	f.grant(t, f.tenant, u.ID, rbac.AppOwnerSlug)

	var refreshed *session.Session
	refreshed, err = f.eng.Refresh(ctx, sess.RefreshToken)
	require.NoError(t, err)
	assert.True(t, refreshed.ExpiresAt.After(time.Now()))
}
