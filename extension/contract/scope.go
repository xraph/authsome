// scope.go: what a dashboard operator may reach.
//
// Two checks stand between a request and a row. The first is the intent's
// `requires` predicate in manifest.yaml, which forge's transport evaluates
// before a handler runs: it decides who is an admin at all. The second is
// here, and it decides which app that admin is acting in. The scope a
// predicate names is relative to the active app, so a handler that skips
// this file turns a tenant admin into an admin of every tenant.
//
// The rules:
//
//   - A row is loaded, then compared with the active app
//     (AppIDFromPrincipal). Another app's row answers exactly like a missing
//     one, so an answer never confirms that a foreign ID exists.
//   - Work that reaches past one app (creating and deleting apps, listing
//     them all, the platform app's roles, global settings) needs
//     MayActAcrossApps.
package contract

import (
	"context"
	"errors"
	"slices"
	"strings"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/device"
	"github.com/xraph/authsome/environment"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/user"
	"github.com/xraph/authsome/webhook"

	"github.com/xraph/forge"
	"github.com/xraph/forge/extensions/dashboard/contract"
)

// ClaimCrossApp is the principal claim that marks an operator who may act in
// apps other than the one they signed in to. The dashboard's auth checker
// sets it to CrossAppAllowed when the session belongs to the platform app and
// holds platform-owner or platform-admin there, and leaves it off otherwise.
//
// Read it through MayActAcrossApps rather than looking at role slugs. Role
// slugs are per app: a tenant can have a role called "platform-admin" that
// has nothing to do with the platform.
const (
	ClaimCrossApp   = "authsome_cross_app"
	CrossAppAllowed = "true"
)

// DashboardAdminRoles are the role slugs that earn "<contributor>.admin" for
// every contributor. The platform pair are cross-app roles on the platform
// app; owner and admin are the per-app pair every app is bootstrapped with.
var DashboardAdminRoles = []string{
	rbac.PlatformOwnerSlug,
	rbac.PlatformAdminSlug,
	rbac.AppOwnerSlug,
	rbac.AppAdminSlug,
}

// MayActAcrossApps reports whether the operator holds a cross-app platform
// role. False for a principal that did not come through the dashboard's auth
// checker.
func MayActAcrossApps(p contract.Principal) bool {
	v, ok := p.Claims[ClaimCrossApp].(string)
	return ok && v == CrossAppAllowed
}

// isPlatformOwner reports whether the operator owns the platform. The
// cross-app claim is what makes the role slug mean the platform app's role.
func isPlatformOwner(p contract.Principal) bool {
	return MayActAcrossApps(p) && p.User != nil && slices.Contains(p.User.Roles, rbac.PlatformOwnerSlug)
}

// notFound is the one answer for a row that is missing and for a row that
// belongs to another app. mapEngineError uses the same code and message.
func notFound() error {
	return &contract.Error{Code: contract.CodeNotFound, Message: "Record not found"}
}

func denied(msg string) error {
	return &contract.Error{Code: contract.CodePermissionDenied, Message: msg}
}

// requireCrossApp refuses an operator who holds no cross-app platform role.
func requireCrossApp(p contract.Principal) error {
	if !MayActAcrossApps(p) {
		return denied("This needs the platform-admin or platform-owner role")
	}
	return nil
}

// inActiveApp turns a loaded row's app into nil or notFound.
func inActiveApp(p contract.Principal, eng *authsome.Engine, appID id.AppID) error {
	if active := AppIDFromPrincipal(p, eng); active.IsNil() || appID != active {
		return notFound()
	}
	return nil
}

// scopedUser loads a user of the active app.
func scopedUser(ctx context.Context, eng *authsome.Engine, p contract.Principal, uid id.UserID) (*user.User, error) {
	u, err := eng.AdminGetUser(ctx, uid)
	if err != nil {
		return nil, mapEngineError(err)
	}
	if err := inActiveApp(p, eng, u.AppID); err != nil {
		return nil, err
	}
	return u, nil
}

// scopedSession loads a session of the active app.
func scopedSession(ctx context.Context, eng *authsome.Engine, p contract.Principal, sid id.SessionID) (*session.Session, error) {
	s, err := eng.Store().GetSession(ctx, sid)
	if err != nil {
		return nil, mapEngineError(err)
	}
	if err := inActiveApp(p, eng, s.AppID); err != nil {
		return nil, err
	}
	return s, nil
}

// scopedDevice loads a device of the active app.
func scopedDevice(ctx context.Context, eng *authsome.Engine, p contract.Principal, did id.DeviceID) (*device.Device, error) {
	d, err := eng.GetDevice(ctx, did)
	if err != nil {
		return nil, mapEngineError(err)
	}
	if err := inActiveApp(p, eng, d.AppID); err != nil {
		return nil, err
	}
	return d, nil
}

// scopedEnv loads an environment of the active app.
func scopedEnv(ctx context.Context, eng *authsome.Engine, p contract.Principal, eid id.EnvironmentID) (*environment.Environment, error) {
	e, err := eng.GetEnvironment(ctx, eid)
	if err != nil {
		return nil, mapEngineError(err)
	}
	if err := inActiveApp(p, eng, e.AppID); err != nil {
		return nil, err
	}
	return e, nil
}

// scopedWebhook loads a webhook of the active app.
func scopedWebhook(ctx context.Context, eng *authsome.Engine, p contract.Principal, wid id.WebhookID) (*webhook.Webhook, error) {
	w, err := eng.GetWebhook(ctx, wid)
	if err != nil {
		return nil, mapEngineError(err)
	}
	if err := inActiveApp(p, eng, w.AppID); err != nil {
		return nil, err
	}
	return w, nil
}

// ────────────────────────────────────────────────────────────────────
// Role grants
// ────────────────────────────────────────────────────────────────────

// requireRoleWrites refuses to change the platform app's roles, or who holds
// them, without a cross-app role. The platform app's own admin and owner run
// that app; its platform-* roles reach every tenant, so handing them out is
// platform work.
func requireRoleWrites(p contract.Principal, eng *authsome.Engine) error {
	if AppIDFromPrincipal(p, eng) == defaultAppID(eng) {
		return requireCrossApp(p)
	}
	return nil
}

// requireAssignable applies the ceilings the REST API puts on a grant. Only
// an owner may grant ownership or change their own roles, and nobody may
// grant a role that confers more than they hold.
//
// The caller is judged in their home app, the one they signed in to, because
// that is where their roles live. For an operator who switched into a tenant
// that is the platform app.
func requireAssignable(ctx context.Context, eng *authsome.Engine, p contract.Principal, role *rbac.Role, target id.UserID) error {
	callerID, err := principalUserID(p)
	if err != nil {
		return err
	}
	activeApp := AppIDFromPrincipal(p, eng)
	home, ownerSlug := activeApp, rbac.AppOwnerSlug
	if MayActAcrossApps(p) {
		// The plain "owner" of the platform app owns that app's data, not
		// the platform, so only platform-owner counts as an owner here.
		home, ownerSlug = defaultAppID(eng), rbac.PlatformOwnerSlug
	}
	roles, err := eng.ListUserRolesInApp(ctx, home, callerID)
	if err != nil {
		return mapEngineError(err)
	}
	held := make([]string, 0, len(roles))
	for _, r := range roles {
		held = append(held, r.Slug)
	}
	isOwner := slices.Contains(held, ownerSlug)

	switch {
	case !isOwner && (role.Slug == rbac.AppOwnerSlug || role.Slug == rbac.PlatformOwnerSlug):
		return denied("Only an owner may grant ownership")
	case slices.Contains(DashboardAdminRoles, role.Slug) && !holdsAny(held, DashboardAdminRoles):
		// The slug alone earns every "<contributor>.admin" scope, whatever
		// permissions the role carries.
		return denied("Only an admin may grant an admin role")
	case !isOwner && target == callerID:
		return denied("You cannot change your own roles")
	}

	perms, err := effectivePermissions(ctx, eng, activeApp, role)
	if err != nil {
		return err
	}
	homeCtx := forge.WithScope(ctx, forge.NewAppScope(home.String()))
	for _, perm := range perms {
		ok, err := eng.HasPermission(homeCtx, callerID, perm.Action, perm.Resource)
		if err != nil {
			return mapEngineError(err)
		}
		if !ok {
			return denied("You cannot grant " + perm.Resource + ":" + perm.Action + " because you do not hold it")
		}
	}
	return nil
}

func holdsAny(held, wanted []string) bool {
	return slices.ContainsFunc(held, func(slug string) bool { return slices.Contains(wanted, slug) })
}

// effectivePermissions collects a role's own permissions and every
// ancestor's, since assigning the role confers all of them.
func effectivePermissions(ctx context.Context, eng *authsome.Engine, appID id.AppID, role *rbac.Role) ([]*rbac.Permission, error) {
	var out []*rbac.Permission
	seen := map[string]bool{}
	for current := role; current != nil && !seen[current.ID]; {
		seen[current.ID] = true
		rid, err := storedRoleID(current.ID)
		if err != nil {
			return nil, mapEngineError(err)
		}
		perms, err := eng.ListRolePermissions(ctx, appID, rid)
		if err != nil {
			return nil, mapEngineError(err)
		}
		out = append(out, perms...)
		parent, err := eng.GetRoleParent(ctx, appID, current)
		if errors.Is(err, rbac.ErrRoleNotFound) {
			break
		}
		if err != nil {
			return nil, mapEngineError(err)
		}
		current = parent
	}
	return out, nil
}

// storedRoleID turns a role ID as the store hands it back, in warden's "role"
// form, into the authsome form the engine takes. The two share the suffix.
func storedRoleID(s string) (id.RoleID, error) {
	if rid, err := id.ParseRoleID(s); err == nil {
		return rid, nil
	}
	_, suffix, ok := strings.Cut(s, "_")
	if !ok {
		return id.RoleID{}, errors.New("invalid role id " + s)
	}
	return id.ParseRoleID(string(id.PrefixRole) + "_" + suffix)
}
