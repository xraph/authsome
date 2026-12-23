package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/forge"
	dashauth "github.com/xraph/forge/extensions/dashboard/auth"
	dashcontract "github.com/xraph/forge/extensions/dashboard/contract"
	"github.com/xraph/forge/extensions/dashboard/contract/dispatcher"
	"github.com/xraph/forge/extensions/dashboard/contract/loader"
	"github.com/xraph/forge/extensions/dashboard/contract/transport"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/device"
	authcontract "github.com/xraph/authsome/extension/contract"
	"github.com/xraph/authsome/id"
	organization "github.com/xraph/authsome/organization"
	orgplugin "github.com/xraph/authsome/plugins/organization"
	"github.com/xraph/authsome/plugins/waitlist"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/webhook"
)

// ──────────────────────────────────────────────────
// Who may do what through the dashboard contract
//
// Every request here takes the path a real one does: authsome's auth checker
// resolves the session, forge's transport evaluates the intent's `requires`
// predicate against the result, and the registered handler runs. Calling a
// handler directly would miss the predicate, and calling the transport with a
// hand-built user would miss what the checker puts on it.
// ──────────────────────────────────────────────────

// signInIntents are the intents that answer without an admin scope, because
// the pages behind them render before anyone has signed in, or are how an
// operator without the scope signs out. Everything else is gated. Adding a
// name here is a security decision.
var signInIntents = map[string]bool{
	"auth.login":           true,
	"auth.logout":          true,
	"auth.config":          true,
	"auth.signup":          true,
	"auth.forgotPassword":  true,
	"auth.resetPassword":   true,
	"auth.setupStatus":     true,
	"auth.setup":           true,
	"auth.dynamicConfig":   true,
	"auth.dynamicRegister": true,
}

// accessFixture is an identityFixture with authsome's own contributor and the
// organization and waitlist plugins behind a real contract transport.
type accessFixture struct {
	*identityFixture
	reg      dashcontract.Registry
	h        http.Handler
	waitlist *waitlist.MemoryStore
}

func newAccessFixture(t *testing.T, opts ...authsome.Option) *accessFixture {
	t.Helper()

	wlStore := waitlist.NewMemoryStore()
	wl := waitlist.New()
	wl.SetWaitlistStore(wlStore)
	f := newIdentityFixtureWith(t, nil, append(opts, authsome.WithPlugin(orgplugin.New()), authsome.WithPlugin(wl))...)

	e := New()
	e.SetLogger(forge.NewNoopLogger())
	e.engine = f.eng
	reg := dashcontract.NewRegistry()
	wreg := dashcontract.NewWardenRegistry()
	d := dispatcher.New(dispatcher.NoopMetricsEmitter{})
	require.NoError(t, e.RegisterContractContributor(d, reg, wreg))
	f.checker.scopes = dashboardScopes{contributors: e.dashContributors.names}

	return &accessFixture{
		identityFixture: f,
		reg:             reg,
		h:               transport.NewHandler(reg, wreg, d, nil),
		waitlist:        wlStore,
	}
}

// answer is what the transport sent back.
type answer struct {
	status int
	body   string
	data   json.RawMessage
	code   dashcontract.ErrorCode
	msg    string
}

func (a answer) ok() bool { return a.status == http.StatusOK && a.code == "" }

// into decodes the answer's data.
func (a answer) into(t *testing.T, v any) {
	t.Helper()
	require.True(t, a.ok(), "want an OK answer, got %d %s", a.status, a.body)
	require.NoError(t, json.Unmarshal(a.data, v))
}

// envelopeFor builds the wire request for an intent, finding its contributor
// and kind in the registry.
func envelopeFor(t *testing.T, reg dashcontract.Registry, intent string, payload any) dashcontract.Request {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	for _, m := range reg.All() {
		for _, in := range m.Intents {
			if in.Name == intent {
				return dashcontract.Request{
					Envelope: "v1", Kind: dashcontract.Kind(in.Kind), Contributor: m.Contributor.Name,
					Intent: intent, IntentVersion: 1, CSRF: "csrf",
					IdempotencyKey: id.NewSessionID().String(), Payload: raw,
				}
			}
		}
	}
	t.Fatalf("intent %s is not registered", intent)
	return dashcontract.Request{}
}

func readAnswer(t *testing.T, w *httptest.ResponseRecorder) answer {
	t.Helper()
	var wire struct {
		Data  json.RawMessage     `json:"data"`
		Error *dashcontract.Error `json:"error"`
	}
	out := answer{status: w.Code, body: w.Body.String()}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &wire), "body: %s", out.body)
	out.data = wire.Data
	if wire.Error != nil {
		out.code, out.msg = wire.Error.Code, wire.Error.Message
	}
	return out
}

// operator is a signed-in dashboard user, optionally switched into an app.
type operator struct {
	f       *accessFixture
	id      id.UserID
	token   string
	cookies map[string]string
}

// operator signs a user up in appID and grants it the given roles there.
func (f *accessFixture) operator(t *testing.T, appID id.AppID, email string, roles ...string) *operator {
	t.Helper()
	uid, token := f.signUp(t, appID, email)
	for _, slug := range roles {
		f.grant(t, appID, uid, slug)
	}
	return &operator{f: f, id: uid, token: token}
}

// in returns the operator with the app switcher set to appID.
func (o *operator) in(appID id.AppID) *operator {
	return &operator{f: o.f, id: o.id, token: o.token, cookies: map[string]string{
		authcontract.AppSwitcherCookie: appID.String(),
	}}
}

func (o *operator) call(t *testing.T, intent string, payload any) answer {
	t.Helper()
	body, err := json.Marshal(envelopeFor(t, o.f.reg, intent, payload))
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/dashboard/v1", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: dashboardCookieName, Value: o.token})
	for name, value := range o.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	info, err := o.f.checker.CheckAuth(req.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, info, "the operator should be signed in")

	w := httptest.NewRecorder()
	o.f.h.ServeHTTP(w, req.WithContext(dashauth.WithUser(req.Context(), info)))
	return readAnswer(t, w)
}

type obj = map[string]any

// assignableID turns a role ID as the engine reports it into the form
// roles.assign takes. The two share the suffix.
func assignableID(role *rbac.Role) string {
	return string(id.PrefixRole) + role.ID[strings.IndexByte(role.ID, '_'):]
}

func (f *accessFixture) roleID(t *testing.T, appID id.AppID, slug string) string {
	t.Helper()
	role, err := f.eng.GetRoleBySlug(context.Background(), appID, slug)
	require.NoError(t, err)
	return assignableID(role)
}

func (f *accessFixture) rolesOf(t *testing.T, appID id.AppID, uid id.UserID) []string {
	t.Helper()
	roles, err := f.eng.ListUserRolesInApp(context.Background(), appID, uid)
	require.NoError(t, err)
	out := make([]string, 0, len(roles))
	for _, r := range roles {
		out = append(out, r.Slug)
	}
	return out
}

func assertDenied(t *testing.T, a answer) {
	t.Helper()
	assert.Equal(t, http.StatusForbidden, a.status, a.body)
	assert.Equal(t, dashcontract.CodePermissionDenied, a.code, a.body)
}

// ──────────────────────────────────────────────────
// The gate
// ──────────────────────────────────────────────────

func TestDashboardAccess_OrdinaryUserCannotTakeOverThePlatform(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	owner := f.roleID(t, f.platform, rbac.PlatformOwnerSlug)
	victim, _ := f.signUp(t, f.platform, "victim@example.com")

	for name, op := range map[string]*operator{
		"tenant user":   f.operator(t, f.tenant, "nobody@example.com"),
		"platform user": f.operator(t, f.platform, "puser@example.com"),
	} {
		assertDenied(t, op.call(t, "roles.list", obj{}))
		assertDenied(t, op.call(t, "roles.assign", obj{"userId": op.id.String(), "roleId": owner}))
		assert.NotContains(t, f.rolesOf(t, f.platform, op.id), rbac.PlatformOwnerSlug, name)

		assertDenied(t, op.call(t, "users.detail", obj{"id": victim.String()}))
		assertDenied(t, op.call(t, "users.delete", obj{"id": victim.String()}))
		assertDenied(t, op.call(t, "sessions.list", obj{}))
		assertDenied(t, op.call(t, "apps.context", obj{}))
	}

	_, err := f.eng.AdminGetUser(context.Background(), victim)
	assert.NoError(t, err, "the victim still exists")
}

// TestDashboardAccess_EveryIntentIsGated walks the live registry rather than a
// list, so an intent added without a predicate fails here.
func TestDashboardAccess_EveryIntentIsGated(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	op := f.operator(t, f.tenant, "gate@example.com")

	seen := 0
	for _, m := range f.reg.All() {
		for _, in := range m.Intents {
			if signInIntents[in.Name] {
				continue
			}
			seen++
			a := op.call(t, in.Name, obj{})
			assert.Equal(t, dashcontract.CodePermissionDenied, a.code, "%s answered an ordinary user: %s", in.Name, a.body)
		}
	}
	assert.Greater(t, seen, 60, "the registry should hold the core, organization and waitlist intents")
}

// TestDashboardAccess_ManifestsDeclareTheirAdminScope covers the plugins the
// fixture does not load. The checker grants "<contributor>.admin" and nothing
// else, so a typo in the scope would lock admins out rather than fail open.
func TestDashboardAccess_ManifestsDeclareTheirAdminScope(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../plugins/*/contract/manifest.yaml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	files = append(files, "contract/manifest.yaml")

	for _, file := range files {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		m, err := loader.Load(bytes.NewReader(raw), file)
		require.NoError(t, err)
		want := []string{"scope:" + m.Contributor.Name + adminScopeSuffix}
		for _, in := range m.Intents {
			got := append([]string{}, in.Requires.All...)
			if m.Contributor.Name == "authsome" && signInIntents[in.Name] {
				assert.Empty(t, got, "%s: %s has to answer before sign-in", file, in.Name)
				continue
			}
			assert.Equal(t, want, got, "%s: %s", file, in.Name)
		}
	}
}

// TestContractServer_RefusesAnonymousCallers: the standalone contract server
// resolves no session, so the predicate is the only thing between the network
// and the handlers.
func TestContractServer_RefusesAnonymousCallers(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	victim, _ := f.signUp(t, f.platform, "accomplice@example.com")

	e := New()
	e.SetLogger(forge.NewNoopLogger())
	e.engine = f.eng
	router := forge.NewRouter()
	require.NoError(t, e.registerContractServer(router))
	srv := httptest.NewServer(router)
	defer srv.Close()

	post := func(intent string, payload any) answer {
		body, err := json.Marshal(envelopeFor(t, e.contractReg, intent, payload))
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			srv.URL+"/_forge/contract/dispatch", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		w := httptest.NewRecorder()
		w.Code = res.StatusCode
		_, err = w.Body.ReadFrom(res.Body)
		require.NoError(t, err)
		return readAnswer(t, w)
	}

	for _, m := range e.contractReg.All() {
		for _, in := range m.Intents {
			if !signInIntents[in.Name] {
				a := post(in.Name, obj{})
				assert.Equal(t, dashcontract.CodePermissionDenied, a.code, "%s answered an anonymous caller: %s", in.Name, a.body)
			}
		}
	}

	assertDenied(t, post("roles.assign", obj{
		"userId": victim.String(), "roleId": f.roleID(t, f.platform, rbac.PlatformOwnerSlug),
	}))
	assert.NotContains(t, f.rolesOf(t, f.platform, victim), rbac.PlatformOwnerSlug)
	assertDenied(t, post("apps.delete", obj{"id": f.tenant.String()}))
	_, err := f.eng.GetApp(context.Background(), f.tenant)
	assert.NoError(t, err)

	for _, intent := range []string{"auth.config", "auth.setupStatus"} {
		assert.True(t, post(intent, obj{}).ok(), "%s backs a page shown before sign-in", intent)
	}
}

// ──────────────────────────────────────────────────
// App scope
// ──────────────────────────────────────────────────

// rows is one of everything the by-ID intents act on, all in one app.
type rows struct {
	user, session, device, env, spareEnv, webhook, role, org, member, waitlist string
	userID                                                                     id.UserID
}

func (f *accessFixture) seed(t *testing.T, appID id.AppID, tag string) rows {
	t.Helper()
	ctx := context.Background()
	st := f.eng.Store()
	uid, _ := f.signUp(t, appID, tag+"@example.com")
	sessions, err := f.eng.ListSessions(ctx, uid)
	require.NoError(t, err)
	require.NotEmpty(t, sessions)

	now := time.Now()
	dev := &device.Device{ID: id.NewDeviceID(), UserID: uid, AppID: appID, Fingerprint: tag, LastSeenAt: now, CreatedAt: now}
	require.NoError(t, st.CreateDevice(ctx, dev))
	hook := &webhook.Webhook{ID: id.NewWebhookID(), AppID: appID, URL: "https://" + tag + ".example.com", Events: []string{"user.created"}, Active: true}
	require.NoError(t, st.CreateWebhook(ctx, hook))
	role := &rbac.Role{AppID: appID.String(), Name: tag, Slug: tag}
	require.NoError(t, f.eng.CreateRole(ctx, role))
	org := &organization.Organization{ID: id.NewOrgID(), AppID: appID, Name: tag, Slug: tag, CreatedBy: uid}
	require.NoError(t, st.CreateOrganization(ctx, org))
	member := &organization.Member{ID: id.NewMemberID(), OrgID: org.ID, UserID: uid, Role: organization.RoleMember}
	require.NoError(t, st.CreateMember(ctx, member))
	entry := &waitlist.WaitlistEntry{ID: id.NewWaitlistID(), AppID: appID, Email: tag + "@example.com", Status: waitlist.StatusPending}
	require.NoError(t, f.waitlist.CreateEntry(ctx, entry))

	envs, err := f.eng.ListEnvironments(ctx, appID)
	require.NoError(t, err)
	spare := ""
	for _, e := range envs {
		if !e.IsDefault {
			spare = e.ID.String()
		}
	}
	require.NotEmpty(t, spare)

	return rows{
		user: uid.String(), userID: uid, session: sessions[0].ID.String(), device: dev.ID.String(),
		env: f.defaultEnv(t, appID).String(), spareEnv: spare, webhook: hook.ID.String(),
		role: assignableID(role), org: org.ID.String(), member: member.ID.String(), waitlist: entry.ID.String(),
	}
}

// missingRows is a well-formed ID of each kind that names nothing.
func missingRows() rows {
	env := id.NewEnvironmentID().String()
	return rows{
		user: id.NewUserID().String(), session: id.NewSessionID().String(), device: id.NewDeviceID().String(),
		env: env, spareEnv: env, webhook: id.NewWebhookID().String(), role: id.NewRoleID().String(),
		org: id.NewOrgID().String(), member: id.NewMemberID().String(), waitlist: id.NewWaitlistID().String(),
	}
}

// byIDCall is one intent aimed at a row by ID.
type byIDCall struct {
	intent  string
	payload obj
}

// byIDCalls lists every intent that reads or changes a row named by ID.
// self is the caller, for calls that name a second row of the caller's own.
func byIDCalls(r, self rows) []byIDCall {
	return []byIDCall{
		{"users.detail", obj{"id": r.user}},
		{"users.update", obj{"id": r.user, "firstName": "Changed"}},
		{"users.ban", obj{"id": r.user, "reason": "x"}},
		{"users.unban", obj{"id": r.user}},
		{"users.delete", obj{"id": r.user}},
		{"sessions.detail", obj{"id": r.session}},
		{"sessions.revoke", obj{"id": r.session}},
		{"sessions.bulkRevoke", obj{"userId": r.user}},
		{"devices.detail", obj{"id": r.device}},
		{"devices.trust", obj{"id": r.device}},
		{"devices.delete", obj{"id": r.device}},
		{"environments.detail", obj{"id": r.env}},
		{"environments.update", obj{"id": r.env, "name": "Changed"}},
		{"environments.clone", obj{"sourceId": r.env, "name": "Clone", "slug": "clone"}},
		{"environments.setDefault", obj{"id": r.spareEnv}},
		{"environments.delete", obj{"id": r.spareEnv}},
		{"environments.switch", obj{"envId": r.env}},
		{"webhooks.detail", obj{"id": r.webhook}},
		{"webhooks.update", obj{"id": r.webhook, "active": false}},
		{"webhooks.delete", obj{"id": r.webhook}},
		{"roles.detail", obj{"id": r.role}},
		{"roles.update", obj{"id": r.role, "name": "Changed"}},
		{"roles.delete", obj{"id": r.role}},
		{"roles.assign", obj{"userId": r.user, "roleId": self.role}},
		{"roles.assign", obj{"userId": self.user, "roleId": r.role}},
		{"roles.unassign", obj{"userId": self.user, "roleId": r.role}},
		{"orgs.detail", obj{"id": r.org}},
		{"orgs.update", obj{"id": r.org, "name": "Changed"}},
		{"orgs.delete", obj{"id": r.org}},
		{"orgs.members", obj{"orgId": r.org}},
		{"orgs.removeMember", obj{"id": r.member}},
		{"waitlist.detail", obj{"id": r.waitlist}},
		{"waitlist.approve", obj{"id": r.waitlist}},
		{"waitlist.reject", obj{"id": r.waitlist}},
		{"waitlist.delete", obj{"id": r.waitlist}},
		{"settings.update", obj{"key": "auth.block_email_aliases", "value": false, "scope": "org", "orgId": r.org}},
		{"settings.enforce", obj{"key": "auth.block_email_aliases", "value": false, "scope": "user", "userId": r.user}},
		{"settings.unenforce", obj{"key": "auth.block_email_aliases", "scope": "org", "orgId": r.org}},
		{"settings.namespace", obj{"namespace": "auth", "scope": "org", "orgId": r.org}},
		{"settings.namespace", obj{"namespace": "auth", "scope": "user", "userId": r.user}},
	}
}

// echoless blanks the IDs an answer repeats back, so answers about different
// rows can be compared.
func echoless(body string, r rows) string {
	for _, v := range []string{r.user, r.session, r.device, r.env, r.spareEnv, r.webhook, r.role, r.org, r.member, r.waitlist} {
		body = strings.ReplaceAll(body, v, "ID")
	}
	return body
}

// snapshot reads back every seeded row so a test can tell whether a refused
// call changed anything.
func (f *accessFixture) snapshot(t *testing.T, r rows) string {
	t.Helper()
	ctx := context.Background()
	st := f.eng.Store()
	out := obj{}
	read := func(name string, v any, err error) {
		require.NoError(t, err, name)
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		out[name] = string(raw)
	}
	parse := func(s string) id.ID {
		v, err := id.Parse(s)
		require.NoError(t, err)
		return v
	}
	u, err := st.GetUser(ctx, r.userID)
	read("user", u, err)
	sessions, err := f.eng.ListSessions(ctx, r.userID)
	read("sessions", len(sessions), err)
	d, err := st.GetDevice(ctx, parse(r.device))
	read("device", d, err)
	for name, raw := range map[string]string{"env": r.env, "spare": r.spareEnv} {
		e, envErr := st.GetEnvironment(ctx, parse(raw))
		read(name, e, envErr)
	}
	w, err := st.GetWebhook(ctx, parse(r.webhook))
	read("webhook", w, err)
	o, err := st.GetOrganization(ctx, parse(r.org))
	read("org", o, err)
	m, err := st.GetMember(ctx, parse(r.member))
	read("member", m, err)
	e, err := f.waitlist.GetEntry(ctx, parse(r.waitlist))
	read("waitlist", e, err)
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	return string(raw)
}

func TestDashboardAccess_AnotherAppsRowAnswersLikeAMissingOne(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	mine := f.seed(t, f.tenant, "mine")
	theirs := f.seed(t, f.platform, "theirs")
	missing := missingRows()
	before := f.snapshot(t, theirs)

	// A platform admin who has switched to the tenant is bound by it too.
	for name, op := range map[string]*operator{
		"tenant owner":            f.operator(t, f.tenant, "towner@example.com", rbac.AppOwnerSlug),
		"platform owner switched": f.operator(t, f.platform, "powner@example.com", rbac.PlatformOwnerSlug).in(f.tenant),
	} {
		foreign, absent := byIDCalls(theirs, mine), byIDCalls(missing, mine)
		for i, c := range foreign {
			got := op.call(t, c.intent, c.payload)
			want := op.call(t, absent[i].intent, absent[i].payload)
			assert.Equal(t, dashcontract.CodeNotFound, got.code, "%s: %s: %s", name, c.intent, got.body)
			assert.Equal(t, want.status, got.status, "%s: %s", name, c.intent)
			assert.Equal(t, echoless(want.body, missing), echoless(got.body, theirs), "%s: %s", name, c.intent)
		}
	}
	assert.Equal(t, before, f.snapshot(t, theirs), "a refused call changed the platform app's rows")
}

func TestDashboardAccess_AdminManagesTheActiveApp(t *testing.T) {
	t.Parallel()
	for name, signIn := range map[string]func(*testing.T, *accessFixture) *operator{
		"tenant admin": func(t *testing.T, f *accessFixture) *operator {
			return f.operator(t, f.tenant, "tadmin@example.com", rbac.AppAdminSlug)
		},
		"platform admin after switching": func(t *testing.T, f *accessFixture) *operator {
			return f.operator(t, f.platform, "padmin@example.com", rbac.PlatformAdminSlug).in(f.tenant)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAccessFixture(t)
			op := signIn(t, f)
			r := f.seed(t, f.tenant, "mine")

			// Reads first, then writes, deletes last. The session goes before the
			// ban, which ends every session the user has.
			for _, c := range []byIDCall{
				{"users.detail", obj{"id": r.user}},
				{"sessions.detail", obj{"id": r.session}},
				{"devices.detail", obj{"id": r.device}},
				{"environments.detail", obj{"id": r.env}},
				{"webhooks.detail", obj{"id": r.webhook}},
				{"roles.detail", obj{"id": r.role}},
				{"orgs.detail", obj{"id": r.org}},
				{"orgs.members", obj{"orgId": r.org}},
				{"waitlist.detail", obj{"id": r.waitlist}},
				{"credentials.detail", obj{}},
				{"apps.detail", obj{"id": f.tenant.String()}},
				{"settings.namespace", obj{"namespace": "auth", "scope": "app"}},
				{"settings.detail", obj{"key": "auth.block_email_aliases"}},
				{"users.update", obj{"id": r.user, "firstName": "Changed"}},
				{"sessions.revoke", obj{"id": r.session}},
				{"users.ban", obj{"id": r.user}},
				{"users.unban", obj{"id": r.user}},
				{"roles.update", obj{"id": r.role, "name": "Changed"}},
				{"roles.assign", obj{"userId": r.user, "roleId": r.role}},
				{"roles.unassign", obj{"userId": r.user, "roleId": r.role}},
				{"roles.create", obj{"name": "Support", "slug": "support"}},
				{"environments.switch", obj{"envId": r.env}},
				{"environments.update", obj{"id": r.env, "name": "Changed"}},
				{"environments.setDefault", obj{"id": r.spareEnv}},
				{"environments.setDefault", obj{"id": r.env}},
				{"environments.clone", obj{"sourceId": r.env, "name": "Clone", "slug": "clone", "type": "staging"}},
				{"devices.trust", obj{"id": r.device}},
				{"waitlist.approve", obj{"id": r.waitlist}},
				{"waitlist.reject", obj{"id": r.waitlist}},
				{"orgs.update", obj{"id": r.org, "name": "Changed"}},
				{"settings.update", obj{"key": "auth.block_email_aliases", "value": false, "scope": "app"}},
				{"users.create", obj{"email": "new@example.com", "password": "SecureP@ss123"}},
				{"apps.update", obj{"id": f.tenant.String(), "name": "Renamed"}},
				{"sessions.bulkRevoke", obj{"userId": r.user}},
				{"devices.delete", obj{"id": r.device}},
				{"environments.delete", obj{"id": r.spareEnv}},
				{"webhooks.delete", obj{"id": r.webhook}},
				{"roles.delete", obj{"id": r.role}},
				{"orgs.removeMember", obj{"id": r.member}},
				{"orgs.delete", obj{"id": r.org}},
				{"waitlist.delete", obj{"id": r.waitlist}},
				{"users.delete", obj{"id": r.user}},
			} {
				a := op.call(t, c.intent, c.payload)
				assert.True(t, a.ok(), "%s: %s", c.intent, a.body)
			}

			list, err := f.eng.ListRoles(context.Background(), f.tenant)
			require.NoError(t, err)
			slugs := make([]string, 0, len(list))
			for _, role := range list {
				slugs = append(slugs, role.Slug)
			}
			assert.Contains(t, slugs, "support", "the role was created in the active app")
			created, err := f.eng.GetUserByEmail(context.Background(), f.tenant, "new@example.com")
			require.NoError(t, err)
			assert.Equal(t, f.tenant, created.AppID)
		})
	}
}

func TestDashboardAccess_ListsShowOnlyTheActiveApp(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	mine := f.seed(t, f.tenant, "mine")
	theirs := f.seed(t, f.platform, "theirs")
	op := f.operator(t, f.tenant, "lister@example.com", rbac.AppOwnerSlug)

	for _, c := range []struct {
		intent       string
		payload      obj
		mine, theirs string
	}{
		{"users.list", obj{}, mine.user, theirs.user},
		{"overview.recentSignups", obj{}, mine.user, theirs.user},
		{"sessions.list", obj{}, mine.session, theirs.session},
		{"sessions.list", obj{"userId": theirs.user}, "", theirs.session},
		{"sessions.list", obj{"userId": mine.user}, mine.session, ""},
		{"devices.list", obj{}, mine.device, theirs.device},
		{"devices.list", obj{"userId": theirs.user}, "", theirs.device},
		{"devices.list", obj{"userId": mine.user}, mine.device, ""},
		{"environments.list", obj{}, mine.env, theirs.env},
		{"webhooks.list", obj{}, mine.webhook, theirs.webhook},
		{"roles.list", obj{}, `"slug":"mine"`, `"slug":"theirs"`},
		{"apps.list", obj{}, f.tenant.String(), f.platform.String()},
		{"apps.context", obj{}, f.tenant.String(), f.platform.String()},
		{"credentials.detail", obj{}, f.tenant.String(), f.platform.String()},
		{"orgs.list", obj{}, mine.org, theirs.org},
		{"waitlist.list", obj{}, mine.waitlist, theirs.waitlist},
	} {
		a := op.call(t, c.intent, c.payload)
		require.True(t, a.ok(), "%s: %s", c.intent, a.body)
		if c.mine != "" {
			assert.Contains(t, a.body, c.mine, c.intent)
		}
		if c.theirs != "" {
			assert.NotContains(t, a.body, c.theirs, "%s showed the platform app's row", c.intent)
		}
	}

	// The tenant holds the seeded user and the operator, one session each,
	// and the one seeded device.
	var stats struct{ Users, Sessions, Devices int }
	op.call(t, "overview.stats", obj{}).into(t, &stats)
	assert.Equal(t, 2, stats.Users)
	assert.Equal(t, 2, stats.Sessions)
	assert.Equal(t, 1, stats.Devices)
}

// TestDashboardAccess_BusyNeighbourDoesNotHideRows: the limit applies to the
// active app's rows. Taking the newest rows of every app and dropping the
// foreign ones would leave a quiet tenant with an empty page.
func TestDashboardAccess_BusyNeighbourDoesNotHideRows(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	mine := f.seed(t, f.tenant, "mine")
	op := f.operator(t, f.tenant, "quiet@example.com", rbac.AppOwnerSlug)
	for _, tag := range []string{"busy-a", "busy-b", "busy-c", "busy-d"} {
		f.seed(t, f.platform, tag)
	}

	a := op.call(t, "sessions.list", obj{"limit": 2})
	assert.Contains(t, a.body, mine.session, a.body)
	a = op.call(t, "devices.list", obj{"limit": 1})
	assert.Contains(t, a.body, mine.device, a.body)
}

func TestDashboardAccess_SignupFormBelongsToTheActiveApp(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	op := f.operator(t, f.tenant, "forms@example.com", rbac.AppOwnerSlug)
	field := obj{"key": "company", "label": "Company", "type": "text"}

	a := op.call(t, "formConfigs.saveSignup", obj{"fields": []obj{field}, "active": true})
	require.True(t, a.ok(), a.body)

	saved, err := f.eng.GetSignupFormConfig(context.Background(), f.tenant)
	require.NoError(t, err)
	require.NotNil(t, saved)
	platform, err := f.eng.ListFormConfigs(context.Background(), f.platform)
	require.NoError(t, err)
	assert.Empty(t, platform)

	assert.Contains(t, op.call(t, "formConfigs.signup", obj{}).body, "company")
	assert.Contains(t, op.call(t, "formConfigs.list", obj{}).body, saved.ID.String())
	require.True(t, op.call(t, "formConfigs.deleteSignup", obj{}).ok())
	left, err := f.eng.ListFormConfigs(context.Background(), f.tenant)
	require.NoError(t, err)
	assert.Empty(t, left)
}

// ──────────────────────────────────────────────────
// Cross-app work
// ──────────────────────────────────────────────────

func TestDashboardAccess_AppLifecycleNeedsAPlatformRole(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)

	for name, op := range map[string]*operator{
		"tenant owner":               f.operator(t, f.tenant, "l-towner@example.com", rbac.AppOwnerSlug),
		"plain admin, platform app":  f.operator(t, f.platform, "l-padmin@example.com", rbac.AppAdminSlug),
		"plain owner, platform app":  f.operator(t, f.platform, "l-powner@example.com", rbac.AppOwnerSlug),
		"tenant role, borrowed slug": f.impostor(t, "l-impostor@example.com"),
	} {
		assertDenied(t, op.call(t, "apps.create", obj{"name": "New", "slug": "new"}))
		assertDenied(t, op.call(t, "apps.delete", obj{"id": f.tenant.String()}))
		assertDenied(t, op.call(t, "apps.update", obj{"id": f.platform.String(), "name": "Owned"}))
		assertDenied(t, op.call(t, "apps.update", obj{"id": f.tenant.String(), "slug": "platform-login"}))

		other := f.platform
		if op.call(t, "apps.detail", obj{"id": f.platform.String()}).ok() {
			other = f.tenant
		}
		got := op.call(t, "apps.detail", obj{"id": other.String()})
		want := op.call(t, "apps.detail", obj{"id": id.NewAppID().String()})
		assert.Equal(t, dashcontract.CodeNotFound, got.code, "%s: %s", name, got.body)
		assert.Equal(t, want.body, got.body, name)
		got = op.call(t, "apps.switch", obj{"appId": other.String()})
		want = op.call(t, "apps.switch", obj{"appId": id.NewAppID().String()})
		assert.Equal(t, dashcontract.CodeNotFound, got.code, "%s: %s", name, got.body)
		assert.Equal(t, want.body, got.body, name)
	}
	tenant, err := f.eng.GetApp(context.Background(), f.tenant)
	require.NoError(t, err)
	assert.Equal(t, "tenant", tenant.Slug)

	op := f.operator(t, f.platform, "l-operator@example.com", rbac.PlatformAdminSlug)
	a := op.call(t, "apps.list", obj{})
	assert.Contains(t, a.body, f.tenant.String())
	assert.Contains(t, a.body, f.platform.String())
	assert.Contains(t, op.call(t, "apps.context", obj{}).body, f.tenant.String())
	assert.True(t, op.call(t, "apps.detail", obj{"id": f.tenant.String()}).ok())
	assert.True(t, op.call(t, "apps.switch", obj{"appId": f.tenant.String()}).ok())
	assert.True(t, op.call(t, "apps.update", obj{"id": f.tenant.String(), "slug": "renamed"}).ok())
	var ack struct{ ID string }
	op.call(t, "apps.create", obj{"name": "New", "slug": "new"}).into(t, &ack)
	assert.True(t, op.call(t, "apps.delete", obj{"id": ack.ID}).ok())
	assert.True(t, op.in(f.tenant).call(t, "apps.switch", obj{"appId": f.platform.String()}).ok(), "and back again")
}

// impostor is a tenant user holding a tenant role an owner named
// "platform-owner". The slug is all it shares with the real one.
func (f *accessFixture) impostor(t *testing.T, email string) *operator {
	t.Helper()
	ctx := context.Background()
	if _, err := f.eng.GetRoleBySlug(ctx, f.tenant, rbac.PlatformOwnerSlug); err != nil {
		require.NoError(t, f.eng.CreateRole(ctx, &rbac.Role{AppID: f.tenant.String(), Name: "Fake", Slug: rbac.PlatformOwnerSlug}))
	}
	return f.operator(t, f.tenant, email, rbac.PlatformOwnerSlug)
}

func TestDashboardAccess_PlatformRolesNeedAPlatformRole(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	op := f.operator(t, f.platform, "r-owner@example.com", rbac.AppOwnerSlug)
	friend, _ := f.signUp(t, f.platform, "r-friend@example.com")
	role := &rbac.Role{AppID: f.platform.String(), Name: "Custom", Slug: "custom"}
	require.NoError(t, f.eng.CreateRole(context.Background(), role))
	custom := assignableID(role)

	assert.True(t, op.call(t, "roles.list", obj{}).ok(), "reading them is fine")
	for _, slug := range []string{rbac.PlatformOwnerSlug, rbac.PlatformAdminSlug} {
		assertDenied(t, op.call(t, "roles.assign", obj{"userId": op.id.String(), "roleId": f.roleID(t, f.platform, slug)}))
		assertDenied(t, op.call(t, "roles.assign", obj{"userId": friend.String(), "roleId": f.roleID(t, f.platform, slug)}))
	}
	assertDenied(t, op.call(t, "roles.unassign", obj{"userId": friend.String(), "roleId": custom}))
	assertDenied(t, op.call(t, "roles.create", obj{"name": "X", "slug": "x"}))
	assertDenied(t, op.call(t, "roles.update", obj{"id": custom, "name": "X"}))
	assertDenied(t, op.call(t, "roles.delete", obj{"id": custom}))
	assert.NotContains(t, f.rolesOf(t, f.platform, op.id), rbac.PlatformOwnerSlug)

	admin := f.operator(t, f.platform, "r-padmin@example.com", rbac.PlatformAdminSlug)
	assert.True(t, admin.call(t, "roles.assign", obj{"userId": friend.String(), "roleId": custom}).ok())
	assert.True(t, admin.call(t, "roles.unassign", obj{"userId": friend.String(), "roleId": custom}).ok())
}

func TestDashboardAccess_GrantsStopAtWhatTheCallerHolds(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	mate, _ := f.signUp(t, f.tenant, "g-mate@example.com")
	peer, _ := f.signUp(t, f.platform, "g-peer@example.com")
	granted := func(a answer) {
		t.Helper()
		assert.True(t, a.ok(), a.body)
	}
	assign := func(op *operator, appID id.AppID, uid id.UserID, slug string) answer {
		return op.call(t, "roles.assign", obj{"userId": uid.String(), "roleId": f.roleID(t, appID, slug)})
	}

	admin := f.operator(t, f.tenant, "g-admin@example.com", rbac.AppAdminSlug)
	assertDenied(t, assign(admin, f.tenant, mate, rbac.AppOwnerSlug))
	assertDenied(t, assign(admin, f.tenant, admin.id, rbac.AppUserSlug))
	granted(assign(admin, f.tenant, mate, rbac.AppAdminSlug))

	// A role is refused for what it confers, not only for its name.
	settingsRole := &rbac.Role{AppID: f.tenant.String(), Name: "Config", Slug: "config"}
	ctx := context.Background()
	require.NoError(t, f.eng.CreateRole(ctx, settingsRole))
	require.NoError(t, f.eng.AddPermission(ctx, f.tenant, &rbac.Permission{
		ID: id.NewPermissionID().String(), RoleID: assignableID(settingsRole), Action: "manage", Resource: "settings",
	}))
	assertDenied(t, assign(admin, f.tenant, mate, "config"))

	owner := f.operator(t, f.tenant, "g-owner@example.com", rbac.AppOwnerSlug)
	granted(assign(owner, f.tenant, mate, "config"))
	granted(assign(owner, f.tenant, mate, rbac.AppOwnerSlug))

	padmin := f.operator(t, f.platform, "g-padmin@example.com", rbac.PlatformAdminSlug, rbac.AppOwnerSlug)
	assertDenied(t, assign(padmin, f.platform, peer, rbac.PlatformOwnerSlug))
	assertDenied(t, assign(padmin, f.platform, padmin.id, rbac.PlatformOwnerSlug))
	granted(assign(padmin, f.platform, peer, rbac.PlatformAdminSlug))

	powner := f.operator(t, f.platform, "g-powner@example.com", rbac.PlatformOwnerSlug)
	granted(assign(powner, f.platform, peer, rbac.PlatformOwnerSlug))
	other, _ := f.signUp(t, f.tenant, "g-other@example.com")
	granted(assign(powner.in(f.tenant), f.tenant, other, rbac.AppOwnerSlug))
}

// TestDashboardAccess_AdminSlugNeedsAnAdminGranter: Dashboard.RoleScopes can
// open the core dashboard to a role that is not an admin. Such an operator
// could otherwise create a role named after an admin one, with no permissions
// to trip the ceiling, and hand out every contributor's admin scope with it.
func TestDashboardAccess_AdminSlugNeedsAnAdminGranter(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t)
	f.checker.scopes.roleScopes = map[string][]string{"support": {"authsome.admin"}}
	ctx := context.Background()
	require.NoError(t, f.eng.CreateRole(ctx, &rbac.Role{AppID: f.tenant.String(), Name: "Support", Slug: "support"}))
	op := f.operator(t, f.tenant, "n-support@example.com", "support")
	mate, _ := f.signUp(t, f.tenant, "n-mate@example.com")

	require.True(t, op.call(t, "users.list", obj{}).ok(), "RoleScopes opens the core intents")
	assertDenied(t, op.call(t, "waitlist.list", obj{}))

	require.True(t, op.call(t, "roles.create", obj{"name": "X", "slug": rbac.PlatformAdminSlug}).ok())
	assertDenied(t, op.call(t, "roles.assign", obj{"userId": mate.String(), "roleId": f.roleID(t, f.tenant, rbac.PlatformAdminSlug)}))
	assert.NotContains(t, f.rolesOf(t, f.tenant, mate), rbac.PlatformAdminSlug)
}

func TestDashboardAccess_SettingsStayInTheActiveApp(t *testing.T) {
	t.Parallel()
	const key = "auth.block_email_aliases"
	f := newAccessFixture(t)
	ctx := context.Background()
	value := func(opts settings.ResolveOpts) string {
		raw, err := f.eng.Settings().Resolve(ctx, key, opts)
		require.NoError(t, err)
		return string(raw)
	}

	owner := f.operator(t, f.tenant, "s-owner@example.com", rbac.AppOwnerSlug)
	for _, appID := range []string{f.platform.String(), id.NewAppID().String()} {
		for _, scope := range []string{"app", ""} {
			for _, intent := range []string{"settings.update", "settings.enforce", "settings.unenforce"} {
				a := owner.call(t, intent, obj{"key": key, "value": false, "scope": scope, "appId": appID})
				assert.Equal(t, dashcontract.CodeNotFound, a.code, "%s: %s", intent, a.body)
			}
			a := owner.call(t, "settings.namespace", obj{"namespace": "auth", "scope": scope, "appId": appID})
			assert.Equal(t, dashcontract.CodeNotFound, a.code, a.body)
		}
	}
	padmin := f.operator(t, f.platform, "s-padmin@example.com", rbac.PlatformAdminSlug)
	for _, op := range []*operator{owner, padmin, f.impostor(t, "s-impostor@example.com")} {
		for _, intent := range []string{"settings.update", "settings.enforce", "settings.unenforce"} {
			assertDenied(t, op.call(t, intent, obj{"key": key, "value": false, "scope": "global"}))
		}
	}
	assert.Equal(t, "true", value(settings.ResolveOpts{AppID: f.platform.String()}))
	assert.Equal(t, "true", value(settings.ResolveOpts{}))

	// Naming the active app is the same as not naming one.
	a := owner.call(t, "settings.update", obj{"key": key, "value": false, "scope": "app", "appId": f.tenant.String()})
	require.True(t, a.ok(), a.body)
	assert.Equal(t, "false", value(settings.ResolveOpts{AppID: f.tenant.String()}))
	assert.Contains(t, owner.call(t, "settings.detail", obj{"key": key}).body, `"value":false`)

	powner := f.operator(t, f.platform, "s-powner@example.com", rbac.PlatformOwnerSlug)
	a = powner.call(t, "settings.update", obj{"key": key, "value": false, "scope": "global"})
	require.True(t, a.ok(), a.body)
	assert.Equal(t, "false", value(settings.ResolveOpts{}))
}

// TestDashboardAccess_SensitiveSettingsAreNotReadBack: an app that sets
// nothing inherits the global value, so reading one back raw would hand the
// deployment's secret to every tenant admin.
func TestDashboardAccess_SensitiveSettingsAreNotReadBack(t *testing.T) {
	t.Parallel()
	const key, secret = "auth.captcha_secret_key", "deployment-wide-secret"
	f := newAccessFixture(t)
	raw, err := json.Marshal(secret)
	require.NoError(t, err)
	require.NoError(t, f.eng.Settings().Set(context.Background(), key, raw, settings.ScopeGlobal, "", "", "", "test"))
	op := f.operator(t, f.tenant, "secret@example.com", rbac.AppOwnerSlug)

	a := op.call(t, "settings.detail", obj{"key": key})

	require.True(t, a.ok(), a.body)
	assert.NotContains(t, a.body, secret)
}
