package authsome

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/xraph/forge"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/rbac"
)

// ErrImpersonationCeiling is returned by Engine.Impersonate when the target
// holds something the caller does not. See Engine.MayActAs.
var ErrImpersonationCeiling = errors.New("authsome: cannot impersonate a user who holds more than you do")

// slugMatchedBy lists, for each role slug that confers authority by its name,
// the slugs that confer at least as much. Comparing permissions alone is not
// enough: the platform-owner routes and the dashboard's admin scopes look at
// the slug, whatever permissions the role carries.
var slugMatchedBy = map[string][]string{
	rbac.PlatformOwnerSlug: {rbac.PlatformOwnerSlug},
	rbac.PlatformAdminSlug: {rbac.PlatformOwnerSlug, rbac.PlatformAdminSlug},
	rbac.AppOwnerSlug:      {rbac.PlatformOwnerSlug, rbac.AppOwnerSlug},
	rbac.AppAdminSlug:      {rbac.PlatformOwnerSlug, rbac.PlatformAdminSlug, rbac.AppOwnerSlug, rbac.AppAdminSlug},
}

// MayActAs reports whether callerID may be handed a credential that signs in
// as targetID in appID, such as an API key bound to that user or a session
// that impersonates them. It is false
// when the target holds anything the caller does not, which makes it the same
// ceiling as the one on granting a role: a role the caller could not grant
// must not be reachable by borrowing a user who has it.
//
// The target's roles are read in appID and in the platform app, because the
// platform-owner checks look a user up there whatever app they belong to. The
// caller is judged by their roles in the same app. A platform-owner or
// platform-admin of the platform app carries that role into every app; its
// plain owner and admin do not.
//
// Callers check first that the target belongs to an app the caller acts in.
func (e *Engine) MayActAs(ctx context.Context, appID id.AppID, callerID, targetID id.UserID) (bool, error) {
	if callerID == targetID {
		return true, nil
	}
	if !e.hasRBACStore() {
		// Without RBAC nobody holds a role to exceed the caller with.
		return true, nil
	}

	apps := []id.AppID{appID}
	var crossApp []string
	platformID := e.PlatformAppID()
	if !platformID.IsNil() {
		slugs, err := e.roleSlugsIn(ctx, platformID, callerID)
		if err != nil {
			return false, err
		}
		for _, slug := range slugs {
			if slug == rbac.PlatformOwnerSlug || slug == rbac.PlatformAdminSlug {
				crossApp = append(crossApp, slug)
			}
		}
		if platformID != appID {
			apps = append(apps, platformID)
		}
	}

	for _, in := range apps {
		ok, err := e.holdsAllOf(ctx, in, callerID, targetID, crossApp)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// holdsAllOf reports whether the caller holds everything the target's roles in
// appID confer. crossApp is the caller's platform-owner and platform-admin
// roles on the platform app.
func (e *Engine) holdsAllOf(ctx context.Context, appID id.AppID, callerID, targetID id.UserID, crossApp []string) (bool, error) {
	theirs, err := e.ListUserRolesInApp(ctx, appID, targetID)
	if err != nil {
		return false, fmt.Errorf("authsome: list target roles: %w", err)
	}
	if len(theirs) == 0 {
		return true, nil
	}

	held, err := e.roleSlugsIn(ctx, appID, callerID)
	if err != nil {
		return false, err
	}
	held = append(held, crossApp...)

	perms := map[rbac.Permission]struct{}{}
	for _, role := range theirs {
		matchedBy, named := slugMatchedBy[e.slugIn(appID, role.Slug)]
		if named && !slices.ContainsFunc(held, func(s string) bool { return slices.Contains(matchedBy, s) }) {
			return false, nil
		}
		if err := e.collectPermissions(ctx, appID, role, perms); err != nil {
			return false, err
		}
	}

	for perm := range perms {
		ok, err := e.hasPermissionIn(ctx, appID, callerID, perm)
		if err == nil && !ok && len(crossApp) > 0 {
			ok, err = e.hasPermissionIn(ctx, e.PlatformAppID(), callerID, perm)
		}
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// slugIn reads a role slug the way it counts in appID. The platform roles
// exist on the platform app only, so a tenant's own role by one of those names
// is worth what the tenant's owner or admin is.
func (e *Engine) slugIn(appID id.AppID, slug string) string {
	if appID == e.PlatformAppID() {
		return slug
	}
	switch slug {
	case rbac.PlatformOwnerSlug:
		return rbac.AppOwnerSlug
	case rbac.PlatformAdminSlug:
		return rbac.AppAdminSlug
	}
	return slug
}

func (e *Engine) roleSlugsIn(ctx context.Context, appID id.AppID, userID id.UserID) ([]string, error) {
	roles, err := e.ListUserRolesInApp(ctx, appID, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: list caller roles: %w", err)
	}
	slugs := make([]string, 0, len(roles))
	for _, r := range roles {
		slugs = append(slugs, e.slugIn(appID, r.Slug))
	}
	return slugs, nil
}

// collectPermissions adds what a role and its ancestors confer to into, keyed
// by action and resource only.
func (e *Engine) collectPermissions(ctx context.Context, appID id.AppID, role *rbac.Role, into map[rbac.Permission]struct{}) error {
	seen := map[string]bool{}
	for current := role; current != nil && !seen[current.ID]; {
		seen[current.ID] = true
		perms, err := e.rbacStore().ListRolePermissions(ctx, appID.String(), current.ID)
		if err != nil {
			return fmt.Errorf("authsome: list role permissions: %w", err)
		}
		for _, p := range perms {
			into[rbac.Permission{Action: p.Action, Resource: p.Resource}] = struct{}{}
		}
		parent, err := e.GetRoleParent(ctx, appID, current)
		if errors.Is(err, rbac.ErrRoleNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		current = parent
	}
	return nil
}

func (e *Engine) hasPermissionIn(ctx context.Context, appID id.AppID, userID id.UserID, perm rbac.Permission) (bool, error) {
	return e.HasPermission(forge.WithScope(ctx, forge.NewAppScope(appID.String())), userID, perm.Action, perm.Resource)
}
