package authsome

import (
	"encoding/json"
	"fmt"

	"github.com/xraph/authsome/formconfig"
	"github.com/xraph/authsome/internal/resourceuri"
	"github.com/xraph/authsome/settings"
)

// ──────────────────────────────────────────────────
// Core settings
// ──────────────────────────────────────────────────

// Category: Authentication

var (
	// SettingRequireEmailVerification gates login on email-verified status.
	//
	// Default flipped from false to true in Phase 2A (2026-05) so signup-created
	// accounts can't be exploited before the user proves email ownership.
	// Existing app configs with an explicit override (true OR false) are
	// unchanged — only the default resolution changes. Apps that relied on
	// the previous false default and have unverified active users should
	// either:
	//   (a) set the global override to false during the rollout window, or
	//   (b) batch-verify their unverified user base before deploy.
	SettingRequireEmailVerification = settings.Define("auth.require_email_verification", true,
		settings.WithDisplayName("Require Email Verification"),
		settings.WithDescription("Block sign-in for accounts with unverified email addresses"),
		settings.WithCategory("Authentication"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, users must verify their email before signing in."),
		settings.WithOrder(5),
	)

	// SettingBlockEmailAliases refuses a sign-up whose address is an alias of
	// an inbox that already has an account: "you+1@example.com" when
	// "you@example.com" exists, or Gmail's dotted spellings. See
	// user.CanonicalEmail for exactly what counts as the same inbox.
	SettingBlockEmailAliases = settings.Define("auth.block_email_aliases", true,
		settings.WithDisplayName("Block Email Aliases"),
		settings.WithDescription("Refuse sign-ups from a +tag or Gmail-dot alias of an address that already has an account"),
		settings.WithCategory("Authentication"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, one inbox gets one account: you+1@example.com cannot sign up if you@example.com already has. Turn off for products where a +alias is a legitimate second account."),
		settings.WithOrder(6),
	)
)

// Category: Token Lifetimes

var (
	// SettingTokenTTLSeconds controls the access token lifetime in seconds.
	SettingTokenTTLSeconds = settings.Define("session.token_ttl_seconds", 3600,
		settings.WithDisplayName("Access Token TTL (seconds)"),
		settings.WithDescription("Lifetime of access tokens in seconds"),
		settings.WithCategory("Token Lifetimes"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(60), Max: new(86400)}),
		settings.WithHelpText("How long access tokens remain valid. Default: 3600 (1 hour)"),
		settings.WithOrder(10),
		settings.WithValidation(validateTokenTTL),
	)

	// SettingRefreshTokenTTLSeconds controls the refresh token lifetime in seconds.
	SettingRefreshTokenTTLSeconds = settings.Define("session.refresh_token_ttl_seconds", 2592000,
		settings.WithDisplayName("Refresh Token TTL (seconds)"),
		settings.WithDescription("Lifetime of refresh tokens in seconds"),
		settings.WithCategory("Token Lifetimes"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(3600), Max: new(7776000)}),
		settings.WithHelpText("How long refresh tokens remain valid. Default: 2592000 (30 days)"),
		settings.WithOrder(20),
		settings.WithValidation(validateRefreshTokenTTL),
	)
)

// Category: Session Behavior

var (
	// SettingRotateRefreshToken controls whether refresh operations issue a new refresh token.
	SettingRotateRefreshToken = settings.Define("session.rotate_refresh_token", true,
		settings.WithDisplayName("Rotate Refresh Token"),
		settings.WithDescription("Issue a new refresh token on each refresh, invalidating the old one"),
		settings.WithCategory("Session Behavior"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, each token refresh issues a new refresh token. Prevents replay attacks."),
		settings.WithOrder(30),
	)

	// SettingBindToIP controls whether sessions are locked to the originating IP.
	SettingBindToIP = settings.Define("session.bind_to_ip", false,
		settings.WithDisplayName("Bind Session to IP"),
		settings.WithDescription("Reject requests from a different IP than the one that created the session"),
		settings.WithCategory("Session Behavior"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, sessions are locked to the original client IP address"),
		settings.WithOrder(40),
	)

	// SettingBindToDevice controls whether sessions are locked to the originating device.
	SettingBindToDevice = settings.Define("session.bind_to_device", false,
		settings.WithDisplayName("Bind Session to Device"),
		settings.WithDescription("Reject requests from a different device/user-agent than the one that created the session"),
		settings.WithCategory("Session Behavior"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, sessions are locked to the original device fingerprint or user-agent"),
		settings.WithOrder(50),
	)

	// SettingCleanupIntervalSeconds controls how often expired sessions are cleaned up.
	SettingCleanupIntervalSeconds = settings.Define("session.cleanup_interval_seconds", 3600,
		settings.WithDisplayName("Cleanup Interval (seconds)"),
		settings.WithDescription("Interval between expired session cleanup runs"),
		settings.WithCategory("Session Behavior"),
		settings.WithScopes(settings.ScopeGlobal),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(60), Max: new(86400)}),
		settings.WithHelpText("How often the engine removes expired sessions. Default: 3600 (1 hour)"),
		settings.WithOrder(60),
	)
)

// Category: Multi-Session

var (
	// SettingMultiSessionEnabled controls whether users can have multiple concurrent sessions.
	SettingMultiSessionEnabled = settings.Define("session.multi_session_enabled", true,
		settings.WithDisplayName("Allow Multiple Sessions"),
		settings.WithDescription("Whether users can have multiple concurrent sessions"),
		settings.WithCategory("Multi-Session"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When disabled, signing in from a new device revokes all existing sessions first"),
		settings.WithOrder(70),
	)

	// SettingMaxActiveSessions controls the maximum number of concurrent sessions per user.
	SettingMaxActiveSessions = settings.Define("session.max_active_sessions", 0,
		settings.WithDisplayName("Maximum Active Sessions"),
		settings.WithDescription("Maximum concurrent sessions per user. 0 means unlimited."),
		settings.WithCategory("Multi-Session"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Min: new(0), Max: new(100)}),
		settings.WithHelpText("When set, oldest sessions are evicted when the limit is reached. 0 = unlimited."),
		settings.WithOrder(80),
		settings.WithVisibleWhen("session.multi_session_enabled", true),
	)
)

// Category: Auto-Refresh

var (
	// SettingAutoRefreshEnabled controls whether near-expiry tokens are auto-refreshed in middleware.
	SettingAutoRefreshEnabled = settings.Define("session.auto_refresh_enabled", true,
		settings.WithDisplayName("Auto-Refresh Tokens"),
		settings.WithDescription("Automatically refresh near-expiry access tokens in middleware"),
		settings.WithCategory("Auto-Refresh"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, the middleware transparently refreshes access tokens approaching expiry and returns new tokens in response headers"),
		settings.WithOrder(90),
	)

	// SettingAutoRefreshThresholdSeconds controls the time window before expiry to trigger auto-refresh.
	SettingAutoRefreshThresholdSeconds = settings.Define("session.auto_refresh_threshold_seconds", 300,
		settings.WithDisplayName("Auto-Refresh Threshold (seconds)"),
		settings.WithDescription("Time before expiry to trigger auto-refresh"),
		settings.WithCategory("Auto-Refresh"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(30), Max: new(3600)}),
		settings.WithHelpText("Access tokens within this many seconds of expiry will be auto-refreshed. Default: 300 (5 minutes)"),
		settings.WithOrder(100),
		settings.WithVisibleWhen("session.auto_refresh_enabled", true),
	)

	// SettingAutoRefreshExposeRefreshToken controls whether the refresh token is
	// included in the X-Auth-Refresh-Token header during auto-refresh.
	SettingAutoRefreshExposeRefreshToken = settings.Define("session.auto_refresh_expose_refresh_token", false,
		settings.WithDisplayName("Expose Refresh Token in Auto-Refresh"),
		settings.WithDescription("Include refresh token in X-Auth-Refresh-Token header during auto-refresh"),
		settings.WithCategory("Auto-Refresh"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithHelpText("When disabled (recommended), only the access token is returned in auto-refresh headers. The refresh token should only be obtained via the /v1/refresh endpoint."),
		settings.WithOrder(101),
		settings.WithVisibleWhen("session.auto_refresh_enabled", true),
	)
)

// Category: JWT Security

var (
	// SettingJWTRequireActiveSession controls whether JWT tokens are cross-checked
	// against the session store to enable immediate revocation. On by default:
	// a JWT that cannot be revoked is a session that outlives a ban.
	SettingJWTRequireActiveSession = settings.Define("session.jwt_require_active_session", true,
		settings.WithDisplayName("Require Active Session for JWT"),
		settings.WithDescription("Cross-check JWT tokens against the session store to enable revocation"),
		settings.WithCategory("JWT Security"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("On by default. JWT tokens are validated against the session store on each request, which adds a DB lookup but makes revocation and IP/device binding take effect at once. Turning it off makes a JWT valid until it expires, whatever happens to the session."),
		settings.WithOrder(55),
	)

	// SettingResourceIdentifier is the resource identifier this app answers to
	// as an OAuth2 resource server (RFC 8707). Empty disables the audience
	// check, which is the default and preserves existing behaviour.
	//
	// Per app rather than per deployment: two apps in one deployment are two
	// different resources, and a token minted for one must not authenticate at
	// the other.
	SettingResourceIdentifier = settings.Define("session.resource_identifier", "",
		settings.WithDisplayName("Resource Identifier"),
		settings.WithDescription("Absolute URI this app answers to as an OAuth2 resource server. Empty disables audience checking."),
		settings.WithCategory("JWT Security"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldText),
		settings.WithHelpText("When set, a token whose aud names a different resource is refused. Example: https://api.example.com"),
		settings.WithValidation(validateResourceIdentifier),
		settings.WithOrder(56),
	)
)

// Category: Session Extension

var (
	// SettingExtendOnActivity controls whether sessions are extended on each authenticated request.
	SettingExtendOnActivity = settings.Define("session.extend_on_activity", true,
		settings.WithDisplayName("Extend Session on Activity"),
		settings.WithDescription("Automatically extend session expiry on each authenticated request"),
		settings.WithCategory("Session Extension"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, each authenticated request resets the session expiry timer, implementing a sliding session window"),
		settings.WithOrder(105),
	)

	// SettingInactivityTimeoutSeconds controls how long a session lives without activity.
	SettingInactivityTimeoutSeconds = settings.Define("session.inactivity_timeout_seconds", 604800,
		settings.WithDisplayName("Inactivity Timeout (seconds)"),
		settings.WithDescription("Session expires after this many seconds of inactivity"),
		settings.WithCategory("Session Extension"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(60), Max: new(2592000)}),
		settings.WithHelpText("The session expiry is reset to now + this value on each request. Default: 604800 (7 days)"),
		settings.WithOrder(106),
		settings.WithVisibleWhen("session.extend_on_activity", true),
	)

	// SettingAbsoluteLifetimeSeconds bounds how long a session may live from
	// the moment it was issued, however active it is. The sliding window and
	// refresh both stop at this deadline.
	SettingAbsoluteLifetimeSeconds = settings.Define("session.absolute_lifetime_seconds", 2592000,
		settings.WithDisplayName("Absolute Session Lifetime (seconds)"),
		settings.WithDescription("A session ends this many seconds after it was issued, no matter how active it is"),
		settings.WithCategory("Session Extension"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldNumber),
		settings.WithUIValidation(formconfig.Validation{Required: true, Min: new(3600), Max: new(31536000)}),
		settings.WithHelpText("Activity extension and refresh never move a session past created_at + this value. Default: 2592000 (30 days)"),
		settings.WithOrder(107),
	)
)

// Category: Cookie Configuration

var (
	// SettingCookieName controls the name of the httpOnly session cookie.
	SettingCookieName = settings.Define("session.cookie_name", "authsome_session_token",
		settings.WithDisplayName("Session Cookie Name"),
		settings.WithDescription("Name of the httpOnly session cookie set on sign-in"),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldText),
		settings.WithHelpText("The cookie name used to store the session token. Default: authsome_session_token"),
		settings.WithOrder(110),
	)

	// SettingCookieDomain controls the Domain attribute of the session cookie.
	SettingCookieDomain = settings.Define("session.cookie_domain", "",
		settings.WithDisplayName("Cookie Domain"),
		settings.WithDescription("Domain attribute for the session cookie. Empty means exact host only."),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldText),
		settings.WithHelpText("Leave empty to scope cookie to the exact host. Set to '.example.com' for cross-subdomain sharing."),
		settings.WithOrder(120),
	)

	// SettingCookiePath controls the Path attribute of the session cookie.
	SettingCookiePath = settings.Define("session.cookie_path", "/",
		settings.WithDisplayName("Cookie Path"),
		settings.WithDescription("Path attribute for the session cookie"),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal),
		settings.WithInputType(formconfig.FieldText),
		settings.WithHelpText("URL path scope for the cookie. Default: / (all paths)"),
		settings.WithOrder(130),
	)

	// SettingCookieSecure controls whether the Secure flag is set on the session cookie.
	SettingCookieSecure = settings.Define("session.cookie_secure", true,
		settings.WithDisplayName("Secure Cookie"),
		settings.WithDescription("Only send cookie over HTTPS connections"),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, cookies are only sent over HTTPS. Automatically disabled for HTTP in development."),
		settings.WithOrder(140),
	)

	// SettingCookieHTTPOnly controls whether the HttpOnly flag is set on the session cookie.
	SettingCookieHTTPOnly = settings.Define("session.cookie_http_only", true,
		settings.WithDisplayName("HttpOnly Cookie"),
		settings.WithDescription("Prevent JavaScript from accessing the session cookie"),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("When enabled, cookies are inaccessible to document.cookie (XSS protection). Strongly recommended."),
		settings.WithOrder(150),
	)

	// SettingCookieSameSite controls the SameSite attribute of the session cookie.
	SettingCookieSameSite = settings.Define("session.cookie_same_site", "lax",
		settings.WithDisplayName("SameSite Policy"),
		settings.WithDescription("SameSite attribute for cross-site request control"),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithInputType(formconfig.FieldSelect),
		settings.WithOptions(
			formconfig.SelectOption{Value: "strict", Label: "Strict"},
			formconfig.SelectOption{Value: "lax", Label: "Lax (Recommended)"},
			formconfig.SelectOption{Value: "none", Label: "None"},
		),
		settings.WithHelpText("Lax allows top-level navigations (OAuth redirects). Strict blocks all cross-site. None requires Secure=true."),
		settings.WithOrder(160),
	)

	// SettingCookieUseHostPrefix opts the session cookie into the
	// __Host- name prefix (RFC 6265bis §4.1.3.2). Browsers require any
	// __Host- cookie to be Secure, have no Domain attribute, and Path=/,
	// which closes the "sibling subdomain plants the cookie" attack on
	// cookie-based session hijacking.
	//
	// Disabled by default for back-compat: enabling renames the cookie
	// from "authsome_session_token" to "__Host-authsome_session_token"
	// (and similarly for any custom name), invalidating sessions from
	// before the toggle. Operators should enable in production AFTER
	// the dashboard surfaces the rename to clients/extensions.
	//
	// When enabled, this setting forces Secure=true and Domain="" on the
	// cookie regardless of the corresponding settings, because a __Host-
	// cookie that violates those is silently rejected by the browser.
	SettingCookieUseHostPrefix = settings.Define("session.cookie_use_host_prefix", false,
		settings.WithDisplayName("Use __Host- Cookie Prefix"),
		settings.WithDescription("Prepend __Host- to the session cookie name; forces Secure=true and Domain=\"\""),
		settings.WithCategory("Cookie Configuration"),
		settings.WithScopes(settings.ScopeGlobal, settings.ScopeApp),
		settings.WithEnforceable(),
		settings.WithHelpText("RFC 6265bis prefix. Closes 'sibling subdomain plants the cookie' attacks on session hijacking. Renames the cookie when toggled — existing sessions become invalid until users sign in again."),
		settings.WithOrder(170),
	)
)

// registerCoreSessionSettings registers all core session settings under the "session" namespace.
func registerCoreSessionSettings(m *settings.Manager) error {
	if err := settings.RegisterTyped(m, "auth", SettingRequireEmailVerification); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "auth", SettingBlockEmailAliases); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingTokenTTLSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingRefreshTokenTTLSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingRotateRefreshToken); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingBindToIP); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingBindToDevice); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCleanupIntervalSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingMultiSessionEnabled); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingMaxActiveSessions); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingAutoRefreshEnabled); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingAutoRefreshThresholdSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingAutoRefreshExposeRefreshToken); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingJWTRequireActiveSession); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingResourceIdentifier); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingExtendOnActivity); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingInactivityTimeoutSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingAbsoluteLifetimeSeconds); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieName); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieDomain); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookiePath); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieSecure); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieHTTPOnly); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieSameSite); err != nil {
		return err
	}
	if err := settings.RegisterTyped(m, "session", SettingCookieUseHostPrefix); err != nil {
		return err
	}
	return registerDPoPSettings(m)
}

// ──────────────────────────────────────────────────
// Validators
// ──────────────────────────────────────────────────

func validateTokenTTL(val json.RawMessage) error {
	var v int
	if err := json.Unmarshal(val, &v); err != nil {
		return fmt.Errorf("invalid value: %w", err)
	}
	if v < 60 || v > 86400 {
		return fmt.Errorf("token TTL must be between 60 and 86400 seconds")
	}
	return nil
}

// validateResourceIdentifier rejects a value that could never match anything.
//
// The setting is compared against a token's aud, which the OAuth2 provider
// already forces through the same RFC 8707 syntax rule. Typing "api.example.com"
// here without a scheme leaves the deployment looking configured while
// matching no token at all, and the symptom is every audienced token being
// refused, which reads like a bug in the check rather than a typo in a text
// box.
//
// Empty stays valid: it is the default and it means the check is off.
func validateResourceIdentifier(val json.RawMessage) error {
	var v string
	if err := json.Unmarshal(val, &v); err != nil {
		return fmt.Errorf("invalid value: %w", err)
	}
	if v == "" {
		return nil
	}
	if msg := resourceuri.SyntaxError(v); msg != "" {
		return fmt.Errorf("invalid resource identifier: %s", msg)
	}
	return nil
}

func validateRefreshTokenTTL(val json.RawMessage) error {
	var v int
	if err := json.Unmarshal(val, &v); err != nil {
		return fmt.Errorf("invalid value: %w", err)
	}
	if v < 3600 || v > 7776000 {
		return fmt.Errorf("refresh token TTL must be between 3600 and 7776000 seconds")
	}
	return nil
}
