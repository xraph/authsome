package apikey

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	log "github.com/xraph/go-utils/log"

	authsome "github.com/xraph/authsome"

	"github.com/xraph/forge"

	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/apitypes"
	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/formconfig"
	"github.com/xraph/authsome/hook"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/telemetry"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/plugin"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/ratelimit"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/strategy"
	"github.com/xraph/authsome/user"
)

// Compile-time interface checks.
var (
	_ plugin.Plugin           = (*Plugin)(nil)
	_ plugin.RouteProvider    = (*Plugin)(nil)
	_ plugin.OnInit           = (*Plugin)(nil)
	_ plugin.StrategyProvider = (*Plugin)(nil)
	_ plugin.SettingsProvider = (*Plugin)(nil)
)

// ──────────────────────────────────────────────────
// Dynamic setting definitions
// ──────────────────────────────────────────────────

var (
	// SettingMaxKeysPerUser controls the maximum number of active API keys per user.
	SettingMaxKeysPerUser = settings.Define("apikey.max_keys_per_user", 0,
		settings.WithDisplayName("Max Keys Per User"),
		settings.WithDescription("Maximum number of active API keys per user (0 = unlimited)"),
		settings.WithCategory("API Keys"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Min: intPtr(0), Max: intPtr(100)}),
		settings.WithHelpText("Set to 0 for unlimited keys. Default: 0"),
		settings.WithOrder(10),
	)

	// SettingDefaultExpirySeconds controls the default TTL for newly created keys.
	SettingDefaultExpirySeconds = settings.Define("apikey.default_expiry_seconds", 0,
		settings.WithDisplayName("Default Key Expiry (seconds)"),
		settings.WithDescription("Default TTL for newly created API keys in seconds (0 = no expiry)"),
		settings.WithCategory("API Keys"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Min: intPtr(0)}),
		settings.WithHelpText("Set to 0 for keys that never expire. Default: 0"),
		settings.WithOrder(20),
	)
)

func intPtr(v int) *int { return &v }

// Config configures the API key plugin.
type Config struct {
	// PathPrefix is the HTTP path prefix for API key routes.
	// Defaults to "/v1/keys".
	PathPrefix string

	// MaxKeysPerUser limits the number of active API keys per user.
	// 0 means unlimited.
	MaxKeysPerUser int

	// DefaultExpiry sets the default TTL for newly created keys.
	// Zero means keys never expire.
	DefaultExpiry time.Duration
}

// apiKeyTouchInterval is how often a key's last use is written.
const apiKeyTouchInterval = time.Minute

// UserResolver resolves a user by ID string.
type UserResolver func(ctx context.Context, userID string) (*user.User, error)

// PrincipalResolver resolves any caller, human or otherwise, by ref. Taken as
// a function rather than the whole engine so the strategy keeps its narrow
// dependency surface, matching UserResolver above.
type PrincipalResolver func(ctx context.Context, ref principal.Ref) (*principal.Principal, error)

// Plugin is the API key authentication plugin.
type Plugin struct {
	config       Config
	store        apikey.Store
	defaultAppID string

	resolveUser UserResolver
	// resolvePrincipal reads the service account's registered kind and state.
	// Service-account keys require successful resolution before authentication.
	resolvePrincipal PrincipalResolver
	chronicle        bridge.Chronicle
	relay            bridge.EventRelay
	hooks            *hook.Bus
	logger           log.Logger
	engine           plugin.Engine
	permChecker      plugin.PermissionChecker

	// failLimiter counts failed key authentications per client address so
	// a guessed key does not get unlimited tries. Nil when the engine has
	// rate limiting off.
	failLimiter ratelimit.Limiter
	failLimit   int
	failWindow  time.Duration

	// gate scores every machine caller through the principal-auth hooks
	// before a session is minted. Populated from the engine during OnInit
	// when the engine implements plugin.PrincipalAuthGateProvider; nil
	// otherwise, in which case Authenticate skips scoring entirely.
	gate PrincipalAuthGate
}

// DeclareSettings implements plugin.SettingsProvider.
func (p *Plugin) DeclareSettings(m *settings.Manager) error {
	if err := settings.RegisterTyped(m, "apikey", SettingMaxKeysPerUser); err != nil {
		return err
	}
	return settings.RegisterTyped(m, "apikey", SettingDefaultExpirySeconds)
}

// New creates a new API key plugin with the given configuration.
// The API key store is resolved automatically from the engine during OnInit.
func New(cfg ...Config) *Plugin {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	if c.PathPrefix == "" {
		c.PathPrefix = "/v1/keys"
	}
	return &Plugin{config: c}
}

// Name returns the plugin name.
func (p *Plugin) Name() string { return "apikey" }

// SetStore allows direct API key store injection for testing.
func (p *Plugin) SetStore(s apikey.Store) { p.store = s }

// OnInit captures bridge references from the engine.
func (p *Plugin) OnInit(_ context.Context, engine plugin.Engine) error {
	p.store = engine.APIKeyStore()
	p.chronicle = bridge.NewBusChronicle(engine.Hooks())
	p.relay = engine.Relay()
	p.hooks = engine.Hooks()
	p.logger = engine.Logger()
	p.resolveUser = engine.ResolveUser
	p.resolvePrincipal = engine.ResolvePrincipal
	p.defaultAppID = engine.DefaultAppID()
	p.engine = engine
	if rl, cfg, ok := authsome.PluginLimiter(engine); ok {
		p.failLimiter = rl
		p.failLimit = cfg.APIKeyFailureLimit
		p.failWindow = cfg.Window()
	}

	if pc, ok := engine.(plugin.PermissionChecker); ok {
		p.permChecker = pc
	}

	// A gate lets the engine score this machine caller through the
	// principal-auth hooks (risk, reputation, geo) before a session is
	// minted. Fetched via the optional provider interface rather than an
	// *authsome.Engine type assertion so this package does not import
	// authsome.
	//
	// The provider returns any (see plugin.PrincipalAuthGateProvider), so a
	// signature drift between the concrete gate and PrincipalAuthGate below
	// would compile cleanly and silently leave p.gate nil, turning off
	// scoring for every machine caller with no error anywhere. That failure
	// mode is worse than never having wired the gate at all, so it is not
	// allowed to be silent: warn loudly when the provider is present but its
	// value does not satisfy this package's gate interface.
	if gp, ok := engine.(plugin.PrincipalAuthGateProvider); ok {
		got := gp.PrincipalAuthGate()
		if gate, ok := got.(PrincipalAuthGate); ok {
			p.gate = gate
		} else if p.logger != nil {
			p.logger.Warn("apikey: principal auth scoring disabled, engine's gate does not satisfy apikey.PrincipalAuthGate",
				log.String("received_type", fmt.Sprintf("%T", got)),
			)
		}
	}

	return nil
}

// Strategy returns the API key authentication strategy.
func (p *Plugin) Strategy() strategy.Strategy {
	return &apikeyStrategy{
		store:            p.store,
		resolveUser:      p.resolveUser,
		resolvePrincipal: p.resolvePrincipal,
		gate:             p.gate,
		failLimiter:      p.failLimiter,
		failLimit:        p.failLimit,
		failWindow:       p.failWindow,
		tel:              telemetry.From(p.engine),
	}
}

// StrategyPriority returns the evaluation priority for the API key strategy.
// API key auth is evaluated after session-based auth (priority 100).
func (p *Plugin) StrategyPriority() int { return 100 }

// ──────────────────────────────────────────────────
// Route Registration
// ──────────────────────────────────────────────────

// RegisterRoutes registers API key management routes on a forge.Router.
func (p *Plugin) RegisterRoutes(router forge.Router) error {
	prefix := p.config.PathPrefix
	// Key management is session-gated. Handlers additionally confine each
	// caller to their own keys unless they hold manage/apikey — see
	// authorizeSubject.
	g := router.Group(prefix,
		forge.WithGroupTags("API Keys"),
		forge.WithGroupAuth("session"),
		forge.WithGroupMiddleware(plugin.SessionGuard(p.engine)...),
	)

	// A key is a durable credential in its owner's name. An agent session
	// reads as its delegating user here, and a key it minted would belong to
	// that user, bound to no grant and outliving it.
	if err := g.POST("", p.handleCreate,
		forge.WithMiddleware(middleware.DenyDelegatedSession()),
		forge.WithSummary("Create API key"),
		forge.WithOperationID("createAPIKey"),
		forge.WithCreatedResponse(CreateKeyResponse{}),
		forge.WithErrorResponses(),
	); err != nil {
		return err
	}

	if err := g.GET("", p.handleList,
		forge.WithSummary("List API keys"),
		forge.WithOperationID("listAPIKeys"),
		forge.WithResponseSchema(http.StatusOK, "API keys list", ListKeysResponse{}),
		forge.WithErrorResponses(),
	); err != nil {
		return err
	}

	return g.DELETE("/:keyId", p.handleRevoke,
		forge.WithSummary("Revoke API key"),
		forge.WithOperationID("revokeAPIKey"),
		forge.WithErrorResponses(),
	)
}

// ──────────────────────────────────────────────────
// Caller authorization
// ──────────────────────────────────────────────────

// callerIsKeyAdmin reports whether the caller may act on other users' keys.
// The permission is evaluated in the caller's own app, so a true answer covers
// that app only: every caller of this must also check that the key, app or
// user it is about to act on belongs there.
// Without an RBAC-capable engine there is no way to prove admin intent, so
// every caller is confined to their own keys — the safe default.
func (p *Plugin) callerIsKeyAdmin(ctx context.Context, caller id.UserID) bool {
	if p.permChecker == nil {
		return false
	}
	ok, err := p.permChecker.HasPermission(ctx, caller, "manage", "apikey")
	if err != nil {
		p.logger.Warn("apikey: permission check failed, denying admin scope",
			log.String("user_id", caller.String()),
			log.String("error", err.Error()),
		)
		return false
	}
	return ok
}

// ownerAppID resolves the app a new key belongs to from the key owner's
// identity: the authenticated user on the context when the owner is the
// caller, the engine's user record otherwise, then the session's app. It
// returns the nil id only when none of those exist (a bare test router).
func (p *Plugin) ownerAppID(ctx forge.Context, ownerID id.UserID) id.AppID {
	goCtx := ctx.Context()
	if u, ok := middleware.UserFrom(goCtx); ok && u != nil && u.ID.String() == ownerID.String() && !u.AppID.IsNil() {
		return u.AppID
	}
	if p.engine != nil {
		if u, err := p.engine.GetUser(goCtx, ownerID); err == nil && u != nil && !u.AppID.IsNil() {
			return u.AppID
		}
	}
	if sess, ok := middleware.SessionFrom(goCtx); ok && sess != nil && !sess.AppID.IsNil() {
		return sess.AppID
	}
	return id.AppID{}
}

// assertOwnerInCallerApp refuses to mint a key for a user outside the caller's
// app. The key would sign in as that user, in that user's app. A user of
// another app gets the same 404 as one that does not exist.
func (p *Plugin) assertOwnerInCallerApp(ctx forge.Context, ownerID id.UserID) error {
	u, err := p.engine.GetUser(ctx.Context(), ownerID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return middleware.InternalError(ctx, fmt.Errorf("failed to resolve key owner: %w", err))
	}
	if err != nil || u == nil || plugin.AssertAppScope(ctx, u.AppID) != nil {
		return forge.NotFound("user not found")
	}
	return nil
}

// assertMayActAs refuses to mint a key for a user who holds more than the
// caller. manage/apikey says the caller may handle other users' keys; it does
// not say they may become a user whose roles they could not grant themselves.
// An engine that cannot compare the two is refused as well.
func (p *Plugin) assertMayActAs(ctx forge.Context, caller, ownerID id.UserID) error {
	refused := forge.Forbidden("cannot create an API key for a user who holds more than you do")
	appID, ok := plugin.CallerAppID(ctx)
	checker, can := p.engine.(plugin.ActAsChecker)
	if !ok || !can {
		return refused
	}
	allowed, err := checker.MayActAs(ctx.Context(), appID, caller, ownerID)
	if err != nil {
		return middleware.InternalError(ctx, fmt.Errorf("failed to compare the caller with the key owner: %w", err))
	}
	if !allowed {
		return refused
	}
	return nil
}

// authorizeSubject resolves whose keys a request may act on. An empty subject
// means "my own". Naming another user requires manage/apikey — otherwise any
// authenticated user could mint a key that authenticates as somebody else.
func (p *Plugin) authorizeSubject(ctx forge.Context, subject string) (id.UserID, error) {
	caller, ok := middleware.UserIDFrom(ctx.Context())
	if !ok || caller.IsNil() {
		return id.UserID{}, forge.Unauthorized("authentication required")
	}
	if strings.TrimSpace(subject) == "" {
		return caller, nil
	}
	target, err := id.ParseUserID(subject)
	if err != nil {
		return id.UserID{}, forge.BadRequest("invalid user_id")
	}
	if target == caller {
		return caller, nil
	}
	if !p.callerIsKeyAdmin(ctx.Context(), caller) {
		return id.UserID{}, forge.Forbidden("cannot manage API keys for another user")
	}
	return target, nil
}

// ──────────────────────────────────────────────────
// Request/Response Types
// ──────────────────────────────────────────────────

// CreateKeyRequest is the request body for creating an API key.
type CreateKeyRequest struct {
	AppID string `json:"app_id"`
	// UserID names the key's owner. Optional — defaults to the authenticated
	// caller. Naming another user requires the manage/apikey permission, and
	// the user may hold nothing the caller does not.
	UserID string   `json:"user_id,omitempty"`
	Name   string   `json:"name"`
	Scopes []string `json:"scopes,omitempty"`
}

// CreateKeyResponse is returned when a key is created.
type CreateKeyResponse struct {
	ID              string   `json:"id"`
	Key             string   `json:"key"`
	KeyPrefix       string   `json:"key_prefix"`
	PublicKey       string   `json:"public_key"`
	PublicKeyPrefix string   `json:"public_key_prefix"`
	Name            string   `json:"name"`
	Scopes          []string `json:"scopes,omitempty"`
	ExpiresAt       *string  `json:"expires_at,omitempty"`
	CreatedAt       string   `json:"created_at"`
}

// ListKeysRequest contains query parameters for listing API keys.
type ListKeysRequest struct {
	AppID  string `query:"app_id"`
	UserID string `query:"user_id,omitempty"`
}

// ListKeysResponse is the response for listing API keys.
type ListKeysResponse struct {
	Keys  []KeyListItem `json:"keys"`
	Total int           `json:"total"`
}

// KeyListItem represents an API key in list responses (no raw key).
type KeyListItem struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	KeyPrefix       string   `json:"key_prefix"`
	PublicKeyPrefix string   `json:"public_key_prefix,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	ExpiresAt       *string  `json:"expires_at,omitempty"`
	LastUsedAt      *string  `json:"last_used_at,omitempty"`
	Revoked         bool     `json:"revoked"`
	CreatedAt       string   `json:"created_at"`
}

// RevokeKeyRequest contains the path parameter for revoking an API key.
type RevokeKeyRequest struct {
	KeyID string `path:"keyId"`
}

// ──────────────────────────────────────────────────
// Forge Handlers
// ──────────────────────────────────────────────────

func (p *Plugin) handleCreate(ctx forge.Context, req *CreateKeyRequest) (*CreateKeyResponse, error) {
	// The route refuses a delegated session too. Checked here as well so a
	// mount without that guard still fails closed.
	if middleware.RefuseDelegated(ctx.Context()) != nil {
		return nil, forge.Forbidden(middleware.DelegatedSessionMessage)
	}
	if req.Name == "" {
		return nil, forge.BadRequest("name is required")
	}

	// user_id is optional and defaults to the caller. Minting a key for
	// another user requires manage/apikey and at least that user's authority.
	userID, err := p.authorizeSubject(ctx, req.UserID)
	if err != nil {
		return nil, err
	}
	if caller, _ := middleware.UserIDFrom(ctx.Context()); userID != caller {
		if scopeErr := p.assertOwnerInCallerApp(ctx, userID); scopeErr != nil {
			return nil, scopeErr
		}
		if ceilingErr := p.assertMayActAs(ctx, caller, userID); ceilingErr != nil {
			return nil, ceilingErr
		}
	}

	// The key is stamped with the owner's app, never a body-supplied one:
	// a key's app decides which tenant every request made with it runs in.
	// A body app_id may only restate the resolved app.
	appID := p.ownerAppID(ctx, userID)
	if req.AppID != "" {
		requested, parseErr := id.ParseAppID(req.AppID)
		if parseErr != nil {
			return nil, forge.BadRequest("invalid app_id")
		}
		if !appID.IsNil() && requested.String() != appID.String() {
			return nil, forge.BadRequest("app_id must match the key owner's app")
		}
		appID = requested
	}
	if appID.IsNil() {
		return nil, forge.BadRequest("app_id is required")
	}

	// Check max keys limit
	if p.config.MaxKeysPerUser > 0 {
		existing, listErr := p.store.ListAPIKeysByUser(ctx.Context(), appID, userID)
		if listErr != nil {
			return nil, middleware.InternalError(ctx, fmt.Errorf("failed to check existing keys: %w", listErr))
		}
		activeCount := 0
		for _, k := range existing {
			if !k.Revoked {
				activeCount++
			}
		}
		if activeCount >= p.config.MaxKeysPerUser {
			return nil, forge.NewHTTPError(http.StatusConflict, fmt.Sprintf("maximum of %d active keys reached", p.config.MaxKeysPerUser))
		}
	}

	// Generate key pair (public + secret).
	publicKey, secretKey, secretHash, publicPrefix, secretPrefix, err := apikey.GenerateKeyPair()
	if err != nil {
		return nil, middleware.InternalError(ctx, fmt.Errorf("failed to generate key pair: %w", err))
	}

	now := time.Now()
	key := &apikey.APIKey{
		ID:              id.NewAPIKeyID(),
		AppID:           appID,
		UserID:          userID,
		Name:            req.Name,
		KeyHash:         secretHash,
		KeyPrefix:       secretPrefix,
		PublicKey:       publicKey,
		PublicKeyPrefix: publicPrefix,
		Scopes:          req.Scopes,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if p.config.DefaultExpiry > 0 {
		exp := now.Add(p.config.DefaultExpiry)
		key.ExpiresAt = &exp
	}

	if err := p.store.CreateAPIKey(ctx.Context(), key); err != nil {
		return nil, middleware.InternalError(ctx, fmt.Errorf("failed to create key: %w", err))
	}

	p.audit(ctx.Context(), hook.ActionAPIKeyCreate, hook.ResourceAPIKey, key.ID.String(), userID.String(), "", bridge.OutcomeSuccess)
	p.relayEvent(ctx.Context(), "apikey.created", "", map[string]string{"user_id": userID.String()})
	p.emitHook(ctx.Context(), hook.ActionAPIKeyCreate, hook.ResourceAPIKey, key.ID.String(), userID.String(), "")

	resp := &CreateKeyResponse{
		ID:              key.ID.String(),
		Key:             secretKey,
		KeyPrefix:       key.KeyPrefix,
		PublicKey:       publicKey,
		PublicKeyPrefix: publicPrefix,
		Name:            key.Name,
		Scopes:          key.Scopes,
		CreatedAt:       key.CreatedAt.Format(time.RFC3339),
	}
	if key.ExpiresAt != nil {
		s := key.ExpiresAt.Format(time.RFC3339)
		resp.ExpiresAt = &s
	}

	return nil, ctx.JSON(http.StatusCreated, resp)
}

func (p *Plugin) handleList(ctx forge.Context, req *ListKeysRequest) (*ListKeysResponse, error) {
	if req.AppID == "" {
		return nil, forge.BadRequest("app_id query parameter is required")
	}

	appID, err := id.ParseAppID(req.AppID)
	if err != nil {
		return nil, forge.BadRequest("invalid app_id")
	}

	caller, ok := middleware.UserIDFrom(ctx.Context())
	if !ok || caller.IsNil() {
		return nil, forge.Unauthorized("authentication required")
	}

	// An app-wide listing is admin-only. Everyone else — whether they asked
	// for a specific user or omitted the filter — sees only their own keys.
	userID := caller
	appWide := req.UserID == "" && p.callerIsKeyAdmin(ctx.Context(), caller)
	if !appWide {
		if userID, err = p.authorizeSubject(ctx, req.UserID); err != nil {
			return nil, err
		}
	}

	// manage/apikey holds in the caller's own app, so anything past the
	// caller's own keys is confined to it.
	if appWide || userID != caller {
		if _, err = plugin.ScopedAppID(ctx, req.AppID); err != nil {
			return nil, err
		}
	}

	var keys []*apikey.APIKey
	if appWide {
		keys, err = p.store.ListAPIKeysByApp(ctx.Context(), appID)
		if err != nil {
			return nil, middleware.InternalError(ctx, fmt.Errorf("failed to list keys: %w", err))
		}
	} else {
		keys, err = p.store.ListAPIKeysByUser(ctx.Context(), appID, userID)
		if err != nil {
			return nil, middleware.InternalError(ctx, fmt.Errorf("failed to list keys: %w", err))
		}
	}

	items := make([]KeyListItem, 0, len(keys))
	for _, k := range keys {
		item := KeyListItem{
			ID:              k.ID.String(),
			Name:            k.Name,
			KeyPrefix:       k.KeyPrefix,
			PublicKeyPrefix: k.PublicKeyPrefix,
			Scopes:          k.Scopes,
			Revoked:         k.Revoked,
			CreatedAt:       k.CreatedAt.Format(time.RFC3339),
		}
		if k.ExpiresAt != nil {
			s := k.ExpiresAt.Format(time.RFC3339)
			item.ExpiresAt = &s
		}
		if k.LastUsedAt != nil {
			s := k.LastUsedAt.Format(time.RFC3339)
			item.LastUsedAt = &s
		}
		items = append(items, item)
	}

	resp := &ListKeysResponse{Keys: items, Total: len(items)}
	return resp, nil
}

func (p *Plugin) handleRevoke(ctx forge.Context, req *RevokeKeyRequest) (*apitypes.Empty, error) {
	if req.KeyID == "" {
		return nil, forge.BadRequest("key id is required")
	}

	keyID, err := id.ParseAPIKeyID(req.KeyID)
	if err != nil {
		return nil, forge.BadRequest("invalid key id")
	}

	key, err := p.store.GetAPIKey(ctx.Context(), keyID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, apikey.ErrNotFound) {
			return nil, forge.NotFound("key not found")
		}
		return nil, middleware.InternalError(ctx, fmt.Errorf("failed to get key: %w", err))
	}

	// Only the key's owner, or an apikey admin of the key's app, may revoke
	// it. Report a miss as 404 so key ids can't be probed for existence.
	caller, ok := middleware.UserIDFrom(ctx.Context())
	if !ok || caller.IsNil() {
		return nil, forge.Unauthorized("authentication required")
	}
	if key.UserID != caller &&
		(plugin.AssertAppScope(ctx, key.AppID) != nil || !p.callerIsKeyAdmin(ctx.Context(), caller)) {
		return nil, forge.NotFound("key not found")
	}

	key.Revoked = true
	key.UpdatedAt = time.Now()
	if err := p.store.UpdateAPIKey(ctx.Context(), key); err != nil {
		return nil, middleware.InternalError(ctx, fmt.Errorf("failed to revoke key: %w", err))
	}

	principalID := key.UserID.String()
	if key.UserID.IsNil() && !key.ServiceAccountID.IsNil() {
		principalID = key.ServiceAccountID.String()
	}
	p.audit(ctx.Context(), hook.ActionAPIKeyRevoke, hook.ResourceAPIKey, key.ID.String(), principalID, "", bridge.OutcomeSuccess)
	p.relayEvent(ctx.Context(), "apikey.revoked", "", map[string]string{"user_id": principalID})
	p.emitHook(ctx.Context(), hook.ActionAPIKeyRevoke, hook.ResourceAPIKey, key.ID.String(), principalID, "")

	return nil, ctx.NoContent(http.StatusNoContent)
}

// ──────────────────────────────────────────────────
// Strategy
// ──────────────────────────────────────────────────

// apikeyStrategy authenticates requests using API keys.
type apikeyStrategy struct {
	store       apikey.Store
	resolveUser UserResolver
	// resolvePrincipal must resolve an active account before a machine session
	// can be created with that account's registered kind.
	resolvePrincipal PrincipalResolver
	// gate scores the caller through the principal-auth hooks. Nil when the
	// engine does not provide one (e.g. in isolated unit tests), in which
	// case Authenticate does not score at all.
	gate PrincipalAuthGate

	// failLimiter, failLimit and failWindow throttle failed authentications
	// per client address. Nil limiter means no throttle.
	failLimiter ratelimit.Limiter
	failLimit   int
	failWindow  time.Duration

	// tel counts every authentication. Nil records nothing.
	tel *telemetry.Metrics
}

// spanAuthenticateAPIKey is the span an API key authentication runs in.
// authsome reads keysmith's store directly here, so keysmith's own validate
// key span never fires for these requests; this one stands in for it.
const spanAuthenticateAPIKey = "authenticate api key"

func failureKey(r *http.Request) string { return "apikey-fail:" + middleware.ClientIP(r) }

// exhausted reports whether the client address has already spent its
// failed-attempt budget for the window.
func (s *apikeyStrategy) exhausted(ctx context.Context, r *http.Request) bool {
	if s.failLimiter == nil || s.failLimit <= 0 {
		return false
	}
	remaining, err := s.failLimiter.Remaining(ctx, failureKey(r), s.failLimit, s.failWindow)
	if err != nil {
		// A limiter that cannot answer refuses: the same fail-closed rule
		// the route middleware applies.
		return true
	}
	return remaining <= 0
}

// refuse counts a failed authentication against the client address and
// returns err unchanged, with the result the counter records.
func (s *apikeyStrategy) refuse(ctx context.Context, r *http.Request, result string, err error) (*strategy.Result, string, error) {
	if s.failLimiter != nil && s.failLimit > 0 {
		_, _ = s.failLimiter.Allow(ctx, failureKey(r), s.failLimit, s.failWindow) //nolint:errcheck // counting only
	}
	return nil, result, err
}

// serviceAccountState returns the service account's registered kind and
// whether it may authenticate at now. Missing, failed and inactive principal
// resolution refuses the key.
func (s *apikeyStrategy) serviceAccountState(ctx context.Context, saID id.ServiceAccountID, now time.Time) (principal.Kind, bool) {
	if s.resolvePrincipal == nil {
		return principal.KindService, false
	}
	// The store resolves any non-user ref by ID and ignores the kind on the
	// way in, so seeding the lookup with KindService is not an assumption
	// about the answer.
	p, err := s.resolvePrincipal(ctx, principal.Ref{Kind: principal.KindService, ID: saID.String()})
	if err != nil || p == nil {
		return principal.KindService, false
	}
	kind := p.Kind
	if kind == "" {
		kind = principal.KindService
	}
	return kind, p.IsActive(now)
}

var _ strategy.Strategy = (*apikeyStrategy)(nil)

// Name returns the strategy name.
func (s *apikeyStrategy) Name() string { return "apikey" }

// Authenticate checks for an API key in the Authorization or X-API-Key header.
// API keys are identified by their marker prefix (ask_, sk_*, pk_*).
// Public keys (pk_*) are rejected — only secret keys can authenticate.
//
// Each authentication of a key-bearing request runs in an authenticate api
// key span and is counted by result. Neither carries the key, its prefix,
// the app or the caller; an unknown prefix and a wrong secret are both
// "invalid", so the counter can't be used to learn which prefixes exist.
func (s *apikeyStrategy) Authenticate(ctx context.Context, r *http.Request) (*strategy.Result, error) {
	rawKey := extractAPIKey(r)
	if rawKey == "" {
		return nil, strategy.NotApplicableError{}
	}
	ctx, span := telemetry.Start(ctx, spanAuthenticateAPIKey)
	defer span.End()
	res, result, err := s.authenticate(ctx, r, rawKey)
	span.SetAttributes(telemetry.AttrResult.String(result))
	if result == telemetry.APIKeyError {
		telemetry.FailErr(span, err)
	}
	s.tel.APIKeyAuth(result)
	return res, err
}

func (s *apikeyStrategy) authenticate(ctx context.Context, r *http.Request, rawKey string) (*strategy.Result, string, error) {
	// An address that has spent its failed-attempt budget is refused before
	// any lookup, so guessing keys costs the guesser the window, not the
	// store a query per guess.
	if s.exhausted(ctx, r) {
		return nil, telemetry.APIKeyThrottled, fmt.Errorf("apikey: too many failed attempts from this address")
	}

	// Reject public keys — they are not for authentication.
	if apikey.IsPublicKey(rawKey) {
		return nil, telemetry.APIKeyInvalid, fmt.Errorf("apikey: public keys (pk_*) cannot be used for authentication; use the secret key (sk_*) instead")
	}

	// Extract the app_id from query or X-App-ID header
	appIDStr := r.Header.Get("X-App-ID")
	if appIDStr == "" {
		appIDStr = r.URL.Query().Get("app_id")
	}
	if appIDStr == "" {
		return nil, telemetry.APIKeyInvalid, fmt.Errorf("apikey: X-App-ID header or app_id query parameter required")
	}

	appID, err := id.ParseAppID(appIDStr)
	if err != nil {
		return nil, telemetry.APIKeyInvalid, fmt.Errorf("apikey: invalid app_id: %w", err)
	}

	// Extract prefix from the raw key for lookup
	prefix := extractPrefix(rawKey)
	if prefix == "" {
		return nil, telemetry.APIKeyInvalid, fmt.Errorf("apikey: invalid key format")
	}

	key, err := s.store.GetAPIKeyByPrefix(ctx, appID, prefix)
	if err != nil {
		return s.refuse(ctx, r, telemetry.APIKeyInvalid, fmt.Errorf("apikey: key not found"))
	}

	// Verify the raw key against stored hash
	if !apikey.VerifyKey(rawKey, key.KeyHash) {
		return s.refuse(ctx, r, telemetry.APIKeyInvalid, fmt.Errorf("apikey: invalid key"))
	}

	if !key.IsValid() {
		return s.refuse(ctx, r, telemetry.APIKeyExpired, fmt.Errorf("apikey: key is revoked or expired"))
	}

	// Record the use (best-effort, never failing auth): a single-column
	// touch, and only when the last one is more than a minute old, so a
	// busy key is one small write a minute rather than a row rewrite per
	// request. A key hashed before the pepper was set is rewritten under
	// it, once, so the legacy digest disappears with use.
	now := time.Now()
	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) >= apiKeyTouchInterval {
		_ = s.store.TouchAPIKey(ctx, key.ID, now) //nolint:errcheck // best-effort update
		key.LastUsedAt = &now
	}
	if apikey.NeedsRehash(rawKey, key.KeyHash) {
		key.KeyHash = apikey.HashKey(rawKey)
		_ = s.store.UpdateAPIKey(ctx, key) //nolint:errcheck // best-effort rehash
	}

	// Score this machine caller through the principal-auth hooks before
	// minting a session. Static API key traffic used to reach here and fire
	// none of the sign-in hooks, so the risk plugins (impossibletravel,
	// ipreputation, anomaly, geofence, vpndetect, riskengine) never saw it.
	// A user-bound key goes through this too: it is machine traffic
	// whoever it is billed to.
	// The kind comes off the registration, not off a constant. A caller whose
	// service account is registered as an agent must read as agent_x
	// everywhere in this request: in Warden's principal_kind attribute, in the
	// ActionPrincipalAuth hook metadata, and in the synthetic session's own
	// Subject(). Hardcoding KindService here made sess.Subject() report
	// service_account:X while the resolved principal reported agent:X for the
	// same caller, so an ABAC policy written on principal_kind == "agent"
	// missed every API-key request an agent ever made.
	subject := principal.Ref{Kind: principal.KindUser, ID: key.UserID.String()}
	subjectKind := principal.KindUser
	if !key.ServiceAccountID.IsNil() {
		var active bool
		subjectKind, active = s.serviceAccountState(ctx, key.ServiceAccountID, now)
		if !active {
			// Only a successfully resolved, active service account can use keys.
			return s.refuse(ctx, r, telemetry.APIKeyDenied, fmt.Errorf("apikey: service account is not active"))
		}
		subject = principal.Ref{Kind: subjectKind, ID: key.ServiceAccountID.String()}
	}
	att := &principal.AuthAttempt{
		Subject:        subject,
		AppID:          key.AppID,
		EnvID:          key.EnvID,
		CredentialKind: "api_key",
		CredentialID:   key.ID.String(),
		IPAddress:      middleware.ClientIP(r),
		UserAgent:      r.UserAgent(),
		At:             now,
	}
	if s.gate != nil {
		if authErr := s.gate.Authorize(ctx, att); authErr != nil {
			return nil, telemetry.APIKeyDenied, fmt.Errorf("apikey: %w", authErr)
		}
	}

	// Handle service-account keys: create a synthetic session without a user.
	if !key.ServiceAccountID.IsNil() {
		syntheticSession := &session.Session{
			ID:               id.NewSessionID(),
			AppID:            key.AppID,
			EnvID:            key.EnvID,
			CreatedAt:        now,
			ExpiresAt:        now.Add(24 * time.Hour),
			PrincipalKind:    subjectKind,
			ServiceAccountID: key.ServiceAccountID,
		}
		if s.gate != nil {
			s.gate.Observe(ctx, att, syntheticSession)
		}
		return &strategy.Result{Session: syntheticSession}, telemetry.APIKeyOK, nil
	}

	// Resolve the user associated with this API key.
	if s.resolveUser == nil {
		return nil, telemetry.APIKeyError, fmt.Errorf("apikey: user resolver not configured")
	}
	// Reject keys that were created without a user binding (a bug
	// in an older dashboard handler used to mint these). Without an
	// explicit guard, resolveUser("") below returns a generic
	// not-found error that surfaces as the unhelpful
	// "authentication required" 401 — we'd rather state the
	// specific cause so operators can re-mint the key correctly.
	if key.UserID.IsNil() {
		return nil, telemetry.APIKeyError, fmt.Errorf("apikey: key %s has no user binding (re-mint via /v1/keys or the dashboard)", key.KeyPrefix)
	}
	u, err := s.resolveUser(ctx, key.UserID.String())
	if err != nil {
		return nil, telemetry.APIKeyError, fmt.Errorf("apikey: resolve user: %w", err)
	}
	if u.IsBanned(now) {
		return s.refuse(ctx, r, telemetry.APIKeyDenied, fmt.Errorf("apikey: user is banned"))
	}

	// Create a synthetic (non-persisted) session for context propagation.
	syntheticSession := &session.Session{
		ID:        id.NewSessionID(),
		AppID:     key.AppID,
		UserID:    key.UserID,
		EnvID:     key.EnvID,
		CreatedAt: now,
		ExpiresAt: now.Add(24 * time.Hour),
	}
	if s.gate != nil {
		s.gate.Observe(ctx, att, syntheticSession)
	}

	return &strategy.Result{User: u, Session: syntheticSession}, telemetry.APIKeyOK, nil
}

// extractAPIKey extracts the API key from the request.
// Recognizes ask_, sk_*, and pk_* prefixed Bearer tokens.
func extractAPIKey(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if auth != "" {
		parts := strings.SplitN(auth, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			token := strings.TrimSpace(parts[1])
			if apikey.IsAPIKey(token) {
				return token
			}
		}
	}

	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}

	return ""
}

// extractPrefix returns the visible prefix of a raw API key.
// Handles ask_, sk_*, and pk_* markers by computing marker length + prefixLen.
func extractPrefix(raw string) string {
	// Determine the marker used.
	markers := []string{
		"sk_test_", "sk_stg_", "sk_live_",
		"pk_test_", "pk_stg_", "pk_live_",
		"ask_",
	}
	for _, m := range markers {
		if strings.HasPrefix(raw, m) {
			need := len(m) + 8 // marker + prefixLen hex chars
			if len(raw) < need {
				return ""
			}
			return raw[:need]
		}
	}
	return ""
}

// ──────────────────────────────────────────────────
// Bridge helpers
// ──────────────────────────────────────────────────

// audit records an audit event via Chronicle (nil-safe).
func (p *Plugin) audit(ctx context.Context, action, resource, resourceID, actorID, tenant, outcome string) {
	if p.chronicle == nil {
		return
	}
	_ = p.chronicle.Record(ctx, &bridge.AuditEvent{ //nolint:errcheck // best-effort audit
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		ActorID:    actorID,
		Tenant:     tenant,
		Outcome:    outcome,
		Severity:   bridge.SeverityInfo,
		Category:   "apikey",
	})
}

// relayEvent sends a webhook event to EventRelay (nil-safe).
func (p *Plugin) relayEvent(ctx context.Context, eventType, tenantID string, data map[string]string) {
	if p.relay == nil {
		return
	}
	_ = p.relay.Send(ctx, &bridge.WebhookEvent{ //nolint:errcheck // best-effort webhook
		Type:     eventType,
		TenantID: tenantID,
		Data:     data,
	})
}

// emitHook fires a global hook event (nil-safe).
func (p *Plugin) emitHook(ctx context.Context, action, resource, resourceID, actorID, tenant string) {
	if p.hooks == nil {
		return
	}
	p.hooks.Emit(ctx, &hook.Event{
		Action:     action,
		Resource:   resource,
		ResourceID: resourceID,
		ActorID:    actorID,
		Tenant:     tenant,
	})
}
