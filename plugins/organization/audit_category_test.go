package organization_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/hook"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/organization"
)

// Chronicle refuses an audit record with no category, so the org events that
// never set one (org.create, the invitation and team events) were dropped.
// Everything the plugin records must reach the sink with a category.
func TestOrgEvents_ReachTheTrailWithACategory(t *testing.T) {
	s := newTxTestSetup(t)
	ch := secutil.NewBufferedChronicle()
	secutil.AttachChronicle(t, s.eng, ch)
	ctx := context.Background()

	o := seedOrg(t, s.plugin, id.NewUserID())
	team := &organization.Team{ID: id.NewTeamID(), OrgID: o.ID, Name: "Ops", Slug: "ops"}
	assert.NoError(t, s.plugin.CreateTeam(ctx, team))
	assert.NoError(t, s.plugin.DeleteTeam(ctx, team.ID))
	inv := &organization.Invitation{
		ID: id.NewInvitationID(), OrgID: o.ID, Email: "x@example.com", Token: "tok-audit",
		Role: organization.RoleMember, Status: organization.InvitationPending,
	}
	assert.NoError(t, s.plugin.CreateInvitation(ctx, inv))
	assert.NoError(t, s.plugin.DeclineInvitation(ctx, inv.Token))

	for _, action := range []string{hook.ActionOrgCreate, hook.ActionTeamCreate, hook.ActionTeamDelete, hook.ActionInvitationDecline} {
		secutil.AssertAuditEvent(t, ch, action, func(ev *bridge.AuditEvent) {
			assert.Equal(t, hook.CategoryOrg, ev.Category, "action %s", action)
		})
	}
	for _, ev := range ch.Events() {
		assert.NotEmpty(t, ev.Category, "event %s reached the sink without a category", ev.Action)
	}
}

// Tenant is the app and OrgID is the org. The invitation and team events put
// the org in Tenant, or nothing at all, so a sink that only takes events for
// its own app refused them.
func TestOrgEvents_NameTheAppAndTheOrg(t *testing.T) {
	f := newAcceptFixture(t)
	ch := secutil.NewBufferedChronicle()
	secutil.AttachChronicle(t, f.eng, ch)
	ctx := context.Background()
	o := f.org

	team := &organization.Team{ID: id.NewTeamID(), OrgID: o.ID, Name: "Ops", Slug: "ops"}
	require.NoError(t, f.plugin.CreateTeam(ctx, team))
	team.Name = "Operations"
	require.NoError(t, f.plugin.UpdateTeam(ctx, team))
	require.NoError(t, f.plugin.DeleteTeam(ctx, team.ID))

	invite := func(email string) *organization.Invitation {
		inv := &organization.Invitation{
			ID: id.NewInvitationID(), OrgID: o.ID, Email: email, Token: "tok-" + email,
			Role: organization.RoleMember, Status: organization.InvitationPending,
		}
		require.NoError(t, f.plugin.CreateInvitation(ctx, inv))
		return inv
	}
	_, err := f.plugin.AcceptInvitationAs(ctx, f.inv.Token, f.invitee)
	require.NoError(t, err)
	require.NoError(t, f.plugin.DeclineInvitation(ctx, invite("decline@example.com").Token))
	pending := invite("pending@example.com")
	_, err = f.plugin.RevokeInvitation(ctx, o.ID, pending.ID)
	require.NoError(t, err)

	for _, action := range []string{
		hook.ActionTeamCreate, hook.ActionTeamUpdate, hook.ActionTeamDelete,
		hook.ActionInvitationAccept, hook.ActionInvitationDecline, hook.ActionInvitationRevoke,
	} {
		secutil.AssertAuditEvent(t, ch, action, func(ev *bridge.AuditEvent) {
			assert.Equal(t, o.AppID.String(), ev.Tenant, "action %s", action)
			assert.Equal(t, o.ID.String(), ev.OrgID, "action %s", action)
		})
	}
}

// Deleting a team that is already gone stays a no-op, not an error.
func TestDeleteTeam_missingTeamIsNotAnError(t *testing.T) {
	s := newTxTestSetup(t)
	require.NoError(t, s.plugin.DeleteTeam(context.Background(), id.NewTeamID()))
}
