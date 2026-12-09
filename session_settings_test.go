package authsome

import (
	"encoding/json"
	"testing"

	log "github.com/xraph/go-utils/log"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/authsome/settings"
)

func TestRegisterCoreSessionSettings_AllRegistered(t *testing.T) {
	mgr := settings.NewManager(nil, log.NewNoopLogger())
	err := registerCoreSessionSettings(mgr)
	require.NoError(t, err)

	// Verify all settings are registered by checking key settings from each category.
	defs := mgr.Definitions()
	keys := make(map[string]bool, len(defs))
	for _, d := range defs {
		keys[d.Key] = true
	}

	assert.True(t, keys["auth.block_email_aliases"], "the email alias check should be registered")

	// Existing settings
	assert.True(t, keys["session.token_ttl_seconds"], "token TTL should be registered")
	assert.True(t, keys["session.refresh_token_ttl_seconds"], "refresh token TTL should be registered")
	assert.True(t, keys["session.rotate_refresh_token"], "rotate refresh token should be registered")
	assert.True(t, keys["session.bind_to_ip"], "bind to IP should be registered")
	assert.True(t, keys["session.bind_to_device"], "bind to device should be registered")
	assert.True(t, keys["session.cookie_name"], "cookie name should be registered")
	assert.True(t, keys["session.cookie_same_site"], "cookie same site should be registered")
	assert.True(t, keys["session.auto_refresh_enabled"], "auto-refresh enabled should be registered")

	// New settings from security fixes
	assert.True(t, keys["session.auto_refresh_expose_refresh_token"], "auto-refresh expose refresh token should be registered")
	assert.True(t, keys["session.jwt_require_active_session"], "JWT require active session should be registered")
}

func TestSettingJWTRequireActiveSession_DefaultTrue(t *testing.T) {
	// On by default: a JWT must be revocable without waiting for expiry.
	var val bool
	err := json.Unmarshal(SettingJWTRequireActiveSession.Def.Default, &val)
	require.NoError(t, err)
	assert.True(t, val, "JWT require active session should default to true")
}

func TestSettingAutoRefreshExposeRefreshToken_DefaultFalse(t *testing.T) {
	// The default value should be false (secure by default).
	var val bool
	err := json.Unmarshal(SettingAutoRefreshExposeRefreshToken.Def.Default, &val)
	require.NoError(t, err)
	assert.False(t, val, "auto-refresh expose refresh token should default to false")
}

func TestSettingRequireEmailVerification_DefaultsToTrue(t *testing.T) {
	// Phase 2A: default flipped from false to true so signup-created accounts
	// can't be exploited before the user proves email ownership.
	var val bool
	err := json.Unmarshal(SettingRequireEmailVerification.Def.Default, &val)
	require.NoError(t, err)
	assert.True(t, val, "SettingRequireEmailVerification must default to true for new app configs (Phase 2A)")
}

func TestSettingRequireEmailVerification_ResolvesTrueWithNoOverrides(t *testing.T) {
	// With no store-level overrides, Get must resolve to the registered default.
	// This guards the runtime resolution path (settings.Get) — not just the JSON.
	mgr := settings.NewManager(settings.NilStore{}, log.NewNoopLogger())
	err := registerCoreSessionSettings(mgr)
	require.NoError(t, err)

	got, err := settings.Get(t.Context(), mgr, SettingRequireEmailVerification, settings.ResolveOpts{AppID: "app_test"})
	require.NoError(t, err)
	assert.True(t, got, "with no overrides, Get must resolve to the new default (true)")
}

func TestDefaultConfig_RefreshLimit(t *testing.T) {
	cfg := DefaultConfig()
	assert.Equal(t, 10, cfg.RateLimit.RefreshLimit, "refresh rate limit should default to 10")
}

func TestDefaultConfig_IntrospectLimit(t *testing.T) {
	cfg := DefaultConfig()
	assert.Equal(t, 20, cfg.RateLimit.IntrospectLimit, "introspect rate limit should default to 20")
}

// TestSettingResourceIdentifier_Validation drives the setting through the
// manager's real write path, so it proves the validator is wired to the
// definition and not merely that the function works.
//
// The value has to survive comparison against a token's aud, which the OAuth2
// provider forces through the same RFC 8707 syntax rule. Accepting a host with
// no scheme leaves a deployment that reads as configured while matching
// nothing, and the symptom is every audienced token being refused.
func TestSettingResourceIdentifier_Validation(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr string
	}{
		{
			name:  "empty means the check is off",
			value: "",
		},
		{
			name:  "an absolute URI is accepted",
			value: "https://api.example.com",
		},
		{
			name:  "a non-http scheme is still an absolute URI",
			value: "urn:example:resource",
		},
		{
			name:    "a bare host is refused",
			value:   "api.example.com",
			wantErr: "is not an absolute URI",
		},
		{
			name:    "a path-only value is refused",
			value:   "/api",
			wantErr: "is not an absolute URI",
		},
		{
			name:    "a fragment is refused",
			value:   "https://api.example.com/#v1",
			wantErr: "must not include a fragment",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := settings.NewManager(settings.NilStore{}, log.NewNoopLogger())
			require.NoError(t, registerCoreSessionSettings(mgr))

			raw, err := json.Marshal(tc.value)
			require.NoError(t, err)

			err = mgr.Set(t.Context(), "session.resource_identifier", raw,
				settings.ScopeGlobal, "", "", "", "test")

			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err, "a value that can never match a token must be refused at write time")
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// Registering into a manager that already holds the keys fails on the first
// one rather than half-registering.
func TestRegisterCoreSessionSettings_RefusesASecondRegistration(t *testing.T) {
	mgr := settings.NewManager(nil, log.NewNoopLogger())
	require.NoError(t, registerCoreSessionSettings(mgr))

	err := registerCoreSessionSettings(mgr)
	assert.ErrorIs(t, err, settings.ErrKeyAlreadyRegistered)
}
