package organization

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	log "github.com/xraph/go-utils/log"

	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/hook"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/organization"
	"github.com/xraph/authsome/page"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/user"
)

// ──────────────────────────────────────────────────
// Organization Management
// ──────────────────────────────────────────────────

// CreateOrganization creates a new organization and adds the creator as owner.
func (p *Plugin) CreateOrganization(ctx context.Context, o *organization.Organization) error {
	if o.CreatedAt.IsZero() {
		now := time.Now()
		o.CreatedAt = now
		o.UpdatedAt = now
	}

	// Checked up front so every backend answers a taken slug the same way.
	// The store's unique index still catches a create that races this check.
	if existing, err := p.store.GetOrganizationBySlug(ctx, o.AppID, o.Slug); err == nil && existing != nil {
		return fmt.Errorf("organization: create organization: %w", ErrSlugTaken)
	}

	if err := p.store.CreateOrganization(ctx, o); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return fmt.Errorf("organization: create organization: %w: %w", ErrSlugTaken, err)
		}
		if p.logger != nil {
			p.logger.Error("organization store: create failed",
				log.String("org_id", o.ID.String()),
				log.String("app_id", o.AppID.String()),
				log.String("env_id", o.EnvID.String()),
				log.String("slug", o.Slug),
				log.String("error", err.Error()),
			)
		}
		return fmt.Errorf("organization: create organization: %w", err)
	}

	member := &organization.Member{
		ID:        id.NewMemberID(),
		OrgID:     o.ID,
		UserID:    o.CreatedBy,
		Role:      organization.RoleOwner,
		CreatedAt: o.CreatedAt,
		UpdatedAt: o.UpdatedAt,
	}
	if err := p.store.CreateMember(ctx, member); err != nil {
		if p.logger != nil {
			p.logger.Error("organization store: add owner member failed",
				log.String("org_id", o.ID.String()),
				log.String("user_id", o.CreatedBy.String()),
				log.String("error", err.Error()),
			)
		}
		return fmt.Errorf("organization: add owner member: %w", err)
	}

	p.plugins.EmitAfterOrgCreate(ctx, o)
	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionOrgCreate,
		Resource:   hook.ResourceOrganization,
		ResourceID: o.ID.String(),
		ActorID:    o.CreatedBy.String(),
		Tenant:     o.AppID.String(),
		Category:   hook.CategoryOrg,
	})
	p.relayEvent(ctx, "org.created", o.AppID.String(), map[string]string{
		"org_id":   o.ID.String(),
		"org_slug": o.Slug,
	})

	return nil
}

// GetOrganization returns an organization by ID.
func (p *Plugin) GetOrganization(ctx context.Context, orgID id.OrgID) (*organization.Organization, error) {
	return p.store.GetOrganization(ctx, orgID)
}

// UpdateOrganization updates an existing organization.
func (p *Plugin) UpdateOrganization(ctx context.Context, o *organization.Organization) error {
	o.UpdatedAt = time.Now()
	if err := p.store.UpdateOrganization(ctx, o); err != nil {
		return fmt.Errorf("organization: update organization: %w", err)
	}
	p.plugins.EmitAfterOrgUpdate(ctx, o)
	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionOrgUpdate,
		Resource:   hook.ResourceOrganization,
		ResourceID: o.ID.String(),
		ActorID:    actorFromContext(ctx),
		Tenant:     o.AppID.String(),
		OrgID:      o.ID.String(),
		Category:   "org",
	})
	return nil
}

// actorFromContext returns the authenticated user acting on the request, or
// "" when the call runs outside a request (a system job, a test).
func actorFromContext(ctx context.Context) string {
	if uid, ok := middleware.UserIDFrom(ctx); ok {
		return uid.String()
	}
	return ""
}

// DeleteOrganization deletes an organization and all of its dependent records
// (members, teams, invitations) before emitting the AfterOrgDelete hook so
// other plugins (subscription, SCIM, …) can clean up their own org-scoped data.
//
// The cascade is delegated to Store.DeleteOrganizationCascade, which each
// backend implements with its native transaction primitive (PgTx / SqliteTx /
// MongoTx) so a midway failure rolls back atomically. EmitAfterOrgDelete only
// fires once the cascade returns nil, so downstream plugins never see an event
// for an org that wasn't actually deleted.
//
// Once the org is gone, every session its members hold that names it as the
// active org has that org cleared, the same as RemoveMember does for one
// member. A failure there is logged, not returned.
func (p *Plugin) DeleteOrganization(ctx context.Context, orgID id.OrgID) error {
	// The cascade is irreversible, so the trail must hold the record first.
	tenant := ""
	meta := map[string]string{}
	if org, err := p.store.GetOrganization(ctx, orgID); err == nil && org != nil {
		tenant = org.AppID.String()
		meta["slug"] = org.Slug
		meta["app_id"] = org.AppID.String()
	}
	if err := p.hooks.EmitCritical(ctx, &hook.Event{
		Action:     hook.ActionOrgDelete,
		Resource:   hook.ResourceOrganization,
		ResourceID: orgID.String(),
		ActorID:    actorFromContext(ctx),
		Tenant:     tenant,
		OrgID:      orgID.String(),
		Severity:   hook.SeverityCritical,
		Category:   "org",
		Metadata:   meta,
	}); err != nil {
		return fmt.Errorf("organization: delete organization: audit trail unavailable: %w", err)
	}
	// The cascade deletes the membership rows, so read who belonged first.
	// Their sessions are cleared once the org is actually gone.
	memberUsers := p.orgMemberUsers(ctx, orgID)
	if err := p.store.DeleteOrganizationCascade(ctx, orgID); err != nil {
		return fmt.Errorf("organization: delete organization: %w", err)
	}
	for _, userID := range memberUsers {
		p.clearActiveOrg(ctx, "delete organization", userID, orgID)
	}
	p.plugins.EmitAfterOrgDelete(ctx, orgID)
	return nil
}

// orgMemberUsers returns the distinct users who hold a membership in orgID.
// A failure is logged and yields nil: clearing sessions is cleanup after the
// delete, and it must not stop the delete itself.
func (p *Plugin) orgMemberUsers(ctx context.Context, orgID id.OrgID) []id.UserID {
	members, err := p.store.ListMembers(ctx, orgID)
	if err != nil {
		p.warn("organization: delete organization: list members failed",
			log.String("org_id", orgID.String()),
			log.String("error", err.Error()),
		)
		return nil
	}
	seen := make(map[string]struct{}, len(members))
	users := make([]id.UserID, 0, len(members))
	for _, m := range members {
		if m == nil {
			continue
		}
		key := m.UserID.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		users = append(users, m.UserID)
	}
	return users
}

// ListUserOrganizations returns all organizations a user belongs to.
func (p *Plugin) ListUserOrganizations(ctx context.Context, userID id.UserID) ([]*organization.Organization, error) {
	return p.store.ListUserOrganizations(ctx, userID)
}

// ListUserOrganizationsPage is the bounded twin for the request path.
func (p *Plugin) ListUserOrganizationsPage(ctx context.Context, userID id.UserID, opts page.Opts) (page.Page[*organization.Organization], error) {
	return p.store.ListUserOrganizationsPage(ctx, userID, opts)
}

// AdminListOrganizations returns all organizations for the given app.
func (p *Plugin) AdminListOrganizations(ctx context.Context, appID id.AppID) ([]*organization.Organization, error) {
	return p.store.ListOrganizations(ctx, appID)
}

// ──────────────────────────────────────────────────
// Member Management
// ──────────────────────────────────────────────────

// AddMember adds a member to an organization.
func (p *Plugin) AddMember(ctx context.Context, m *organization.Member) error {
	if m.CreatedAt.IsZero() {
		now := time.Now()
		m.CreatedAt = now
		m.UpdatedAt = now
	}
	if err := p.store.CreateMember(ctx, m); err != nil {
		return fmt.Errorf("organization: add member: %w", err)
	}
	p.plugins.EmitAfterMemberAdd(ctx, m)
	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionMemberAdd,
		Resource:   hook.ResourceMember,
		ResourceID: m.ID.String(),
		ActorID:    actorFromContext(ctx),
		Tenant:     p.tenantForOrg(ctx, m.OrgID),
		OrgID:      m.OrgID.String(),
		Category:   "org",
		Metadata: map[string]string{
			"member_user_id": m.UserID.String(),
			"role":           string(m.Role),
		},
	})
	return nil
}

// tenantForOrg resolves the app an organization belongs to for events that
// only have the org id in hand.
func (p *Plugin) tenantForOrg(ctx context.Context, orgID id.OrgID) string {
	org, err := p.store.GetOrganization(ctx, orgID)
	if err != nil || org == nil {
		return ""
	}
	return org.AppID.String()
}

// RemoveMember removes a member from an organization.
func (p *Plugin) RemoveMember(ctx context.Context, memberID id.MemberID) error {
	// Resolved before the delete so BeforeMemberRemove subscribers can see who
	// is leaving which org. AfterMemberRemove carries only the id, which is
	// not enough to revoke anything scoped to the pair.
	//
	// store.DeleteMember is a documented no-op on a missing row (it matches
	// the SQL backends), which made RemoveMember idempotent before this
	// method existed. GetMember does not share that no-op behavior, so a
	// retry of an already-completed removal is treated as success rather
	// than surfaced as ErrNotFound: there is no member left to describe to
	// BeforeMemberRemove subscribers, so neither hook fires in that case.
	member, err := p.store.GetMember(ctx, memberID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("organization: remove member: %w", err)
	}
	if err := p.plugins.EmitBeforeMemberRemove(ctx, member); err != nil {
		return fmt.Errorf("organization: remove member: %w", err)
	}
	// If DeleteMember fails here, the Before hook has already run (and, for
	// agentauth, already revoked grants) with no rollback. That is the
	// fail-safe direction: a spurious revoke from a delete that didn't
	// actually happen is recoverable, whereas leaving a departed member's
	// grants live because the delete failed silently would not be.
	if err := p.store.DeleteMember(ctx, memberID); err != nil {
		return fmt.Errorf("organization: remove member: %w", err)
	}
	p.clearActiveOrg(ctx, "remove member", member.UserID, member.OrgID)
	p.plugins.EmitAfterMemberRemove(ctx, memberID)
	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionMemberRemove,
		Resource:   hook.ResourceMember,
		ResourceID: memberID.String(),
		ActorID:    actorFromContext(ctx),
		Tenant:     p.tenantForOrg(ctx, member.OrgID),
		OrgID:      member.OrgID.String(),
		Category:   "org",
		Metadata: map[string]string{
			"member_user_id": member.UserID.String(),
			"role":           string(member.Role),
		},
	})
	return nil
}

// clearActiveOrg drops orgID as the active organization from every session
// userID holds, so a removed member's existing sessions stop acting in the
// org they just left (or that was just deleted). The sessions themselves stay
// signed in, with no active org, the same as SwitchActiveOrg to an empty org.
// op names the caller in the log lines.
//
// The membership is already gone when this runs, so a failure here is logged
// and not returned: reporting the removal as failed would be wrong, and
// requests from those sessions are refused by the membership checks anyway.
//
// An access token minted before the removal still carries its org_id claim
// until it expires. The next refresh mints one from the cleared session.
func (p *Plugin) clearActiveOrg(ctx context.Context, op string, userID id.UserID, orgID id.OrgID) {
	sessions, err := p.store.ListUserSessions(ctx, userID)
	if err != nil {
		p.warn("organization: "+op+": list sessions failed",
			log.String("user_id", userID.String()),
			log.String("org_id", orgID.String()),
			log.String("error", err.Error()),
		)
		return
	}
	for _, sess := range sessions {
		if sess == nil || sess.OrgID.String() != orgID.String() {
			continue
		}
		// Work on a copy: a store may hand back the record it holds.
		cleared := *sess
		cleared.OrgID = id.OrgID{}
		if err := p.store.UpdateSession(ctx, &cleared); err != nil {
			p.warn("organization: "+op+": clear active org failed",
				log.String("session_id", sess.ID.String()),
				log.String("org_id", orgID.String()),
				log.String("error", err.Error()),
			)
		}
	}
}

func (p *Plugin) warn(msg string, fields ...log.Field) {
	if p.logger != nil {
		p.logger.Warn(msg, fields...)
	}
}

// ListMembers returns all members of an organization.
func (p *Plugin) ListMembers(ctx context.Context, orgID id.OrgID) ([]*organization.Member, error) {
	return p.store.ListMembers(ctx, orgID)
}

// ListMembersPage is the bounded twin for the request path.
func (p *Plugin) ListMembersPage(ctx context.Context, orgID id.OrgID, opts page.Opts) (page.Page[*organization.Member], error) {
	return p.store.ListMembersPage(ctx, orgID, opts)
}

// UpdateMemberRole updates a member's role within an organization.
func (p *Plugin) UpdateMemberRole(ctx context.Context, memberID id.MemberID, role organization.MemberRole) (*organization.Member, error) {
	member, err := p.store.GetMember(ctx, memberID)
	if err != nil {
		return nil, fmt.Errorf("organization: update member role: %w", err)
	}

	member.Role = role
	member.UpdatedAt = time.Now()
	if err := p.store.UpdateMember(ctx, member); err != nil {
		return nil, fmt.Errorf("organization: update member role: %w", err)
	}

	p.plugins.EmitAfterMemberRoleChange(ctx, member)

	// Resolve names for notification template variables (best-effort). The
	// address and name are delivery data and stay out of the trail.
	hookMeta := map[string]string{
		"new_role":       string(role),
		"member_user_id": member.UserID.String(),
	}
	private := map[string]string{}
	if u, err := p.store.GetUser(ctx, member.UserID); err == nil {
		private["user_name"] = u.Name()
		private["email"] = u.Email
	}
	tenant := ""
	if org, err := p.store.GetOrganization(ctx, member.OrgID); err == nil {
		hookMeta["org_name"] = org.Name
		tenant = org.AppID.String()
	}

	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionMemberRoleChange,
		Resource:   hook.ResourceMember,
		ResourceID: member.ID.String(),
		ActorID:    actorFromContext(ctx),
		Tenant:     tenant,
		OrgID:      member.OrgID.String(),
		Category:   "org",
		Metadata:   hookMeta,
		Private:    private,
	})
	p.relayEvent(ctx, "org.member.role_changed", member.OrgID.String(), map[string]string{
		"member_id": member.ID.String(),
		"role":      string(role),
	})

	return member, nil
}

// ──────────────────────────────────────────────────
// Invitation Management
// ──────────────────────────────────────────────────

// CreateInvitation creates an organization invitation. An invitation with no
// ExpiresAt gets one from Config.InvitationTTL (seven days by default).
func (p *Plugin) CreateInvitation(ctx context.Context, inv *organization.Invitation) error {
	if inv.CreatedAt.IsZero() {
		inv.CreatedAt = time.Now()
	}
	if inv.ExpiresAt.IsZero() {
		if ttl := p.config.invitationTTL(); ttl > 0 {
			inv.ExpiresAt = inv.CreatedAt.Add(ttl)
		}
	}
	if inv.SentAt.IsZero() {
		inv.SentAt = inv.CreatedAt
	}
	if err := p.store.CreateInvitation(ctx, inv); err != nil {
		return fmt.Errorf("organization: create invitation: %w", err)
	}
	p.sendInvitationEmail(ctx, inv)
	return nil
}

// invitationSender is what the notification plugin offers for mailing an
// invitation. The organization plugin finds it by name at send time, so the
// two can be registered in either order.
type invitationSender interface {
	SendInvitation(ctx context.Context, email, inviterName, orgName, acceptURL string) error
}

// sendInvitationEmail mails inv, whose Token must still be the plaintext, to
// the invited address. It is best effort: with no URL template or no
// notification plugin it logs once and does nothing, and a failed send is
// logged, never returned, so the invitation still exists and an admin can
// resend it.
func (p *Plugin) sendInvitationEmail(ctx context.Context, inv *organization.Invitation) {
	if p.config.InvitationURLTemplate == "" || inv.Token == "" {
		p.skipOnce("organization: invitation email not sent: Config.InvitationURLTemplate is empty")
		return
	}
	var sender invitationSender
	if p.plugins != nil {
		if np := p.plugins.Plugin("notification"); np != nil {
			if s, ok := np.(invitationSender); ok {
				sender = s
			}
		}
	}
	if sender == nil {
		p.skipOnce("organization: invitation email not sent: no notification plugin registered")
		return
	}

	orgName := ""
	if o, err := p.store.GetOrganization(ctx, inv.OrgID); err == nil {
		orgName = o.Name
	}
	var inviter *user.User
	if u, err := p.store.GetUser(ctx, inv.InviterID); err == nil {
		inviter = u
	}
	acceptURL := strings.ReplaceAll(p.config.InvitationURLTemplate, "{token}", url.QueryEscape(inv.Token))
	if err := sender.SendInvitation(ctx, inv.Email, inviterName(inviter), orgName, acceptURL); err != nil {
		p.warn("organization: send invitation email failed",
			log.String("invitation_id", inv.ID.String()),
			log.String("error", err.Error()),
		)
	}
}

// skipOnce logs msg at info level the first time only.
func (p *Plugin) skipOnce(msg string) {
	p.skipLogged.Do(func() {
		if p.logger != nil {
			p.logger.Info(msg)
		}
	})
}

// ListInvitations lists invitations for an organization.
func (p *Plugin) ListInvitations(ctx context.Context, orgID id.OrgID) ([]*organization.Invitation, error) {
	return p.store.ListInvitations(ctx, orgID)
}

// ListInvitationsPage is the bounded twin for the request path.
func (p *Plugin) ListInvitationsPage(ctx context.Context, orgID id.OrgID, opts page.Opts) (page.Page[*organization.Invitation], error) {
	return p.store.ListInvitationsPage(ctx, orgID, opts)
}

// AcceptInvitation accepts a pending invitation by token and adds whichever
// account owns the invited email (primary or secondary) as a member. It does
// not check who is asking, so call it only from code you trust. The HTTP
// endpoint uses AcceptInvitationAs instead.
func (p *Plugin) AcceptInvitation(ctx context.Context, token string) (*organization.Member, error) {
	return p.acceptInvitation(ctx, token, id.UserID{}, false)
}

// AcceptInvitationAs accepts a pending invitation on behalf of userID, the
// signed-in caller. It succeeds only when userID owns the invited email,
// primary or secondary. Anyone else gets store.ErrNotFound, exactly what an
// unknown token gets, and the invitation is left untouched.
func (p *Plugin) AcceptInvitationAs(ctx context.Context, token string, userID id.UserID) (*organization.Member, error) {
	if userID.IsNil() {
		return nil, invitationNotFound("accept")
	}
	return p.acceptInvitation(ctx, token, userID, true)
}

// invitationNotFound is the one answer for a token that is unknown and for a
// token that belongs to someone else, so the caller cannot tell them apart.
func invitationNotFound(verb string) error {
	return fmt.Errorf("organization: %s invitation: %w", verb, store.ErrNotFound)
}

// invitationForInvitee loads the invitation behind token for its invitee.
// Whoever is not the invitee (including a token that is unknown) gets
// invitationNotFound before anything about the invitation, its state or its
// expiry is looked at or changed. With requireCaller false the caller is
// trusted and only the invitee's account is resolved.
func (p *Plugin) invitationForInvitee(ctx context.Context, verb, token string, callerID id.UserID, requireCaller bool) (*organization.Invitation, *user.User, error) {
	inv, err := p.store.GetInvitationByToken(ctx, token)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, invitationNotFound(verb)
		}
		return nil, nil, fmt.Errorf("organization: %s invitation: %w", verb, err)
	}

	org, err := p.store.GetOrganization(ctx, inv.OrgID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// An invitation whose organization is gone reads as unknown.
			return nil, nil, invitationNotFound(verb)
		}
		return nil, nil, fmt.Errorf("organization: %s invitation: org lookup: %w", verb, err)
	}

	// The account that owns the invited address, primary or secondary.
	u, err := p.store.GetUserByAnyEmail(ctx, org.AppID, id.Nil, inv.Email)
	if requireCaller {
		if errors.Is(err, store.ErrNotFound) || (err == nil && u.ID.String() != callerID.String()) {
			return nil, nil, invitationNotFound(verb)
		}
		if err == nil {
			// Owning the address is not enough; it has to be verified, or
			// anyone could attach someone else's address to their account.
			verified, vErr := p.ownsVerifiedEmail(ctx, org.AppID, u, inv.Email)
			if vErr != nil {
				return nil, nil, fmt.Errorf("organization: %s invitation: read email: %w", verb, vErr)
			}
			if !verified {
				return nil, nil, invitationNotFound(verb)
			}
		}
	}
	if err != nil {
		if requireCaller {
			return nil, nil, fmt.Errorf("organization: %s invitation: user lookup: %w", verb, err)
		}
		// A trusted caller may act on an invitation whose invitee has no
		// account yet; only accepting needs one.
		u = nil
	}
	return inv, u, nil
}

// ownsVerifiedEmail says whether u holds email as a verified address: its
// primary with EmailVerified set, or a secondary marked verified. The same
// rule wakflo's invitation preview applies.
func (p *Plugin) ownsVerifiedEmail(ctx context.Context, appID id.AppID, u *user.User, email string) (bool, error) {
	rec, err := p.store.GetUserEmailRecord(ctx, appID, id.Nil, email)
	if errors.Is(err, store.ErrNotFound) {
		// No row for the address: only the user's own primary can match.
		return strings.EqualFold(strings.TrimSpace(u.Email), strings.TrimSpace(email)) && u.EmailVerified, nil
	}
	if err != nil {
		return false, err
	}
	return rec.Verified || (rec.IsPrimary && u.EmailVerified), nil
}

func (p *Plugin) acceptInvitation(ctx context.Context, token string, callerID id.UserID, requireCaller bool) (*organization.Member, error) {
	inv, u, err := p.invitationForInvitee(ctx, "accept", token, callerID, requireCaller)
	if err != nil {
		return nil, err
	}

	if inv.Status != organization.InvitationPending {
		return nil, notPendingError(inv.Status)
	}
	if u == nil {
		return nil, fmt.Errorf("organization: accept invitation: user not found for email: %w", store.ErrNotFound)
	}

	if !inv.ExpiresAt.IsZero() && time.Now().After(inv.ExpiresAt) {
		inv.Status = organization.InvitationExpired
		_ = p.store.UpdateInvitation(ctx, inv) //nolint:errcheck // best-effort revoke
		return nil, fmt.Errorf("organization: accept invitation: %w", ErrInvitationExpired)
	}

	// Mark the invitation accepted only once we know who is taking it, so a
	// refused attempt leaves it pending.
	inv.Status = organization.InvitationAccepted
	if updateErr := p.store.UpdateInvitation(ctx, inv); updateErr != nil {
		return nil, fmt.Errorf("organization: accept invitation: %w", updateErr)
	}

	// Create member
	now := time.Now()
	member := &organization.Member{
		ID:        id.NewMemberID(),
		OrgID:     inv.OrgID,
		UserID:    u.ID,
		Role:      inv.Role,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := p.store.CreateMember(ctx, member); err != nil {
		return nil, fmt.Errorf("organization: accept invitation: create member: %w", err)
	}

	p.plugins.EmitAfterMemberAdd(ctx, member)
	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionInvitationAccept,
		Resource:   hook.ResourceInvitation,
		ResourceID: inv.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     p.tenantForOrg(ctx, inv.OrgID),
		OrgID:      inv.OrgID.String(),
		Category:   hook.CategoryOrg,
	})
	p.relayEvent(ctx, "org.invitation.accepted", inv.OrgID.String(), map[string]string{
		"invitation_id": inv.ID.String(),
		"member_id":     member.ID.String(),
		"email":         inv.Email,
	})

	return member, nil
}

// ResendInvitationInterval is how long an invitation must wait between sends.
const ResendInvitationInterval = time.Minute

// GetInvitation returns an invitation of orgID by ID. An invitation that
// belongs to another organization is store.ErrNotFound, the same as one that
// does not exist.
func (p *Plugin) GetInvitation(ctx context.Context, orgID id.OrgID, invID id.InvitationID) (*organization.Invitation, error) {
	inv, err := p.store.GetInvitation(ctx, invID)
	if err != nil {
		return nil, fmt.Errorf("organization: get invitation: %w", err)
	}
	if inv.OrgID.String() != orgID.String() {
		return nil, fmt.Errorf("organization: get invitation: %w", store.ErrNotFound)
	}
	return inv, nil
}

// ResendInvitation gives a pending or expired invitation a new token and a
// fresh Config.InvitationTTL, so the link already sent stops working. The
// returned invitation carries the new plaintext Token; it is the only copy, so
// whoever delivers the invitation must take it from here. Accepted, declined
// and revoked invitations return ErrInvitationNotActionable, and a second send
// inside ResendInvitationInterval returns ErrInvitationResendTooSoon.
func (p *Plugin) ResendInvitation(ctx context.Context, orgID id.OrgID, invID id.InvitationID) (*organization.Invitation, error) {
	inv, err := p.GetInvitation(ctx, orgID, invID)
	if err != nil {
		return nil, err
	}
	if inv.Status != organization.InvitationPending && inv.Status != organization.InvitationExpired {
		return nil, fmt.Errorf("organization: resend invitation (status: %s): %w", inv.Status, ErrInvitationNotActionable)
	}
	lastSent := inv.SentAt
	if lastSent.IsZero() {
		lastSent = inv.CreatedAt
	}
	now := time.Now()
	if now.Sub(lastSent) < ResendInvitationInterval {
		return nil, fmt.Errorf("organization: resend invitation: %w", ErrInvitationResendTooSoon)
	}

	token, err := account.GenerateVerificationToken()
	if err != nil {
		return nil, fmt.Errorf("organization: resend invitation: %w", err)
	}
	inv.Token = token
	inv.TokenHash = store.HashToken(token)
	inv.Status = organization.InvitationPending
	inv.SentAt = now
	if ttl := p.config.invitationTTL(); ttl > 0 {
		inv.ExpiresAt = now.Add(ttl)
	}
	if err := p.store.UpdateInvitation(ctx, inv); err != nil {
		return nil, fmt.Errorf("organization: resend invitation: %w", err)
	}
	p.emitInvitationEvent(ctx, hook.ActionInvitationResend, "org.invitation.resent", inv)
	p.sendInvitationEmail(ctx, inv)
	return inv, nil
}

// RevokeInvitation withdraws a pending or expired invitation. The row stays,
// marked revoked, so the audit trail has something to point at; its token
// stops working. Anything else returns ErrInvitationNotActionable.
func (p *Plugin) RevokeInvitation(ctx context.Context, orgID id.OrgID, invID id.InvitationID) (*organization.Invitation, error) {
	inv, err := p.GetInvitation(ctx, orgID, invID)
	if err != nil {
		return nil, err
	}
	if inv.Status != organization.InvitationPending && inv.Status != organization.InvitationExpired {
		return nil, fmt.Errorf("organization: revoke invitation (status: %s): %w", inv.Status, ErrInvitationNotActionable)
	}
	inv.Status = organization.InvitationRevoked
	if err := p.store.UpdateInvitation(ctx, inv); err != nil {
		return nil, fmt.Errorf("organization: revoke invitation: %w", err)
	}
	p.emitInvitationEvent(ctx, hook.ActionInvitationRevoke, "org.invitation.revoked", inv)
	return inv, nil
}

// emitInvitationEvent fires the org hook and the webhook relay for an
// invitation the signed-in admin resent or revoked. Billing recounts seats off
// these.
func (p *Plugin) emitInvitationEvent(ctx context.Context, action, relayType string, inv *organization.Invitation) {
	actor := ""
	if uid, ok := middleware.UserIDFrom(ctx); ok {
		actor = uid.String()
	}
	p.hooks.Emit(ctx, &hook.Event{
		Action:     action,
		Resource:   hook.ResourceInvitation,
		ResourceID: inv.ID.String(),
		ActorID:    actor,
		Tenant:     p.tenantForOrg(ctx, inv.OrgID),
		OrgID:      inv.OrgID.String(),
		Category:   hook.CategoryOrg,
	})
	p.relayEvent(ctx, relayType, inv.OrgID.String(), map[string]string{
		"invitation_id": inv.ID.String(),
		"email":         inv.Email,
	})
}

// DeclineInvitation declines a pending invitation by token. It does not
// check who is asking, so call it only from code you trust. The HTTP
// endpoint uses DeclineInvitationAs instead.
func (p *Plugin) DeclineInvitation(ctx context.Context, token string) error {
	return p.declineInvitation(ctx, token, id.UserID{}, false)
}

// DeclineInvitationAs declines an invitation on behalf of userID, the
// signed-in caller, under the same rule as AcceptInvitationAs: only the
// invitee may, and anyone else gets store.ErrNotFound with nothing changed.
func (p *Plugin) DeclineInvitationAs(ctx context.Context, token string, userID id.UserID) error {
	if userID.IsNil() {
		return invitationNotFound("decline")
	}
	return p.declineInvitation(ctx, token, userID, true)
}

func (p *Plugin) declineInvitation(ctx context.Context, token string, callerID id.UserID, requireCaller bool) error {
	inv, _, err := p.invitationForInvitee(ctx, "decline", token, callerID, requireCaller)
	if err != nil {
		return err
	}

	if inv.Status != organization.InvitationPending {
		return notPendingError(inv.Status)
	}

	inv.Status = organization.InvitationDeclined
	if err := p.store.UpdateInvitation(ctx, inv); err != nil {
		return fmt.Errorf("organization: decline invitation: %w", err)
	}

	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionInvitationDecline,
		Resource:   hook.ResourceInvitation,
		ResourceID: inv.ID.String(),
		Tenant:     p.tenantForOrg(ctx, inv.OrgID),
		OrgID:      inv.OrgID.String(),
		Category:   hook.CategoryOrg,
	})
	p.relayEvent(ctx, "org.invitation.declined", inv.OrgID.String(), map[string]string{
		"invitation_id": inv.ID.String(),
		"email":         inv.Email,
	})

	return nil
}

// ──────────────────────────────────────────────────
// Team Management
// ──────────────────────────────────────────────────

// CreateTeam creates a new team within an organization.
func (p *Plugin) CreateTeam(ctx context.Context, t *organization.Team) error {
	if t.CreatedAt.IsZero() {
		now := time.Now()
		t.CreatedAt = now
		t.UpdatedAt = now
	}

	if err := p.store.CreateTeam(ctx, t); err != nil {
		return fmt.Errorf("organization: create team: %w", err)
	}

	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionTeamCreate,
		Resource:   hook.ResourceTeam,
		ResourceID: t.ID.String(),
		Tenant:     p.tenantForOrg(ctx, t.OrgID),
		OrgID:      t.OrgID.String(),
		Category:   hook.CategoryOrg,
	})
	p.relayEvent(ctx, "org.team.created", t.OrgID.String(), map[string]string{
		"team_id":   t.ID.String(),
		"team_slug": t.Slug,
	})

	return nil
}

// GetTeam returns a team by ID.
func (p *Plugin) GetTeam(ctx context.Context, teamID id.TeamID) (*organization.Team, error) {
	return p.store.GetTeam(ctx, teamID)
}

// UpdateTeam updates an existing team.
func (p *Plugin) UpdateTeam(ctx context.Context, t *organization.Team) error {
	t.UpdatedAt = time.Now()
	if err := p.store.UpdateTeam(ctx, t); err != nil {
		return fmt.Errorf("organization: update team: %w", err)
	}

	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionTeamUpdate,
		Resource:   hook.ResourceTeam,
		ResourceID: t.ID.String(),
		Tenant:     p.tenantForOrg(ctx, t.OrgID),
		OrgID:      t.OrgID.String(),
		Category:   hook.CategoryOrg,
	})

	return nil
}

// DeleteTeam deletes a team.
func (p *Plugin) DeleteTeam(ctx context.Context, teamID id.TeamID) error {
	// Read before the delete, because the event below names the team's org and
	// app. Deleting a missing team is a no-op on the SQL stores, so a failed read
	// doesn't stop the delete.
	var tenant, orgID string
	if t, err := p.store.GetTeam(ctx, teamID); err == nil && t != nil {
		tenant, orgID = p.tenantForOrg(ctx, t.OrgID), t.OrgID.String()
	}

	if err := p.store.DeleteTeam(ctx, teamID); err != nil {
		return fmt.Errorf("organization: delete team: %w", err)
	}

	p.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionTeamDelete,
		Resource:   hook.ResourceTeam,
		ResourceID: teamID.String(),
		Tenant:     tenant,
		OrgID:      orgID,
		Category:   hook.CategoryOrg,
	})

	return nil
}

// ListTeams returns all teams in an organization.
func (p *Plugin) ListTeams(ctx context.Context, orgID id.OrgID) ([]*organization.Team, error) {
	return p.store.ListTeams(ctx, orgID)
}

// ListTeamsPage is the bounded twin for the request path.
func (p *Plugin) ListTeamsPage(ctx context.Context, orgID id.OrgID, opts page.Opts) (page.Page[*organization.Team], error) {
	return p.store.ListTeamsPage(ctx, orgID, opts)
}

// IsOrgSlugAvailable checks whether a slug is available for an app.
func (p *Plugin) IsOrgSlugAvailable(ctx context.Context, appID id.AppID, slug string) (bool, error) {
	_, err := p.store.GetOrganizationBySlug(ctx, appID, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		return false, fmt.Errorf("organization: check slug: %w", err)
	}
	return false, nil
}

// ──────────────────────────────────────────────────
// Internal helpers
// ──────────────────────────────────────────────────

func (p *Plugin) relayEvent(ctx context.Context, eventType, tenantID string, data map[string]string) {
	if p.relay == nil {
		return
	}
	if err := p.relay.Send(ctx, &bridge.WebhookEvent{
		Type:     eventType,
		TenantID: tenantID,
		Data:     data,
	}); err != nil {
		p.logger.Warn("organization: relay event failed",
			log.String("type", eventType),
			log.String("error", err.Error()),
		)
	}
}

func (p *Plugin) resolveAppID(raw string) (id.AppID, error) {
	if raw != "" {
		return id.ParseAppID(raw)
	}
	return id.ParseAppID(p.defaultAppID)
}

// resolveDefaultEnv looks up the default environment for an app. Used
// when an org-create call comes in without env_id resolved on the
// request context (e.g. a client that doesn't pass X-Environment-ID
// and skipped the EnvironmentMiddleware). Surfaces a non-nil error
// when the app has no default env configured — the caller should
// translate that into a 4xx rather than letting the store's NOT NULL
// constraint blow up with a 500.
func (p *Plugin) resolveDefaultEnv(ctx context.Context, appID id.AppID) (id.EnvironmentID, error) {
	env, err := p.store.GetDefaultEnvironment(ctx, appID)
	if err != nil {
		return id.EnvironmentID{}, fmt.Errorf("get default env: %w", err)
	}
	if env == nil {
		return id.EnvironmentID{}, fmt.Errorf("app %s has no default environment", appID)
	}
	return env.ID, nil
}
