package authsome_test

import (
	"context"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/secutil"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/store/memory"

	"github.com/xraph/keysmith"
	ksmemory "github.com/xraph/keysmith/store/memory"

	"github.com/xraph/warden"
	wardenmem "github.com/xraph/warden/store/memory"
)

func newTestEngine(t *testing.T, opts ...authsome.Option) (*authsome.Engine, *memory.Store) {
	t.Helper()
	return newTestEngineWith(t, memory.New(), opts...)
}

// newTestEngineOver is newTestEngine with the engine running on wrapped, a
// store built over s (for instance one that hides or fails a method). The
// platform app is seeded in s.
func newTestEngineOver(t *testing.T, s *memory.Store, wrapped store.Store, opts ...authsome.Option) (*authsome.Engine, *memory.Store) {
	t.Helper()
	return newTestEngineWith(t, s, append([]authsome.Option{authsome.WithStore(wrapped)}, opts...)...)
}

func newTestEngineWith(t *testing.T, s *memory.Store, opts ...authsome.Option) (*authsome.Engine, *memory.Store) {
	t.Helper()

	// Seed the platform app at the canonical test AppID BEFORE
	// engine.Start, so bootstrap adopts it via slug "platform" and
	// engine.SignUp's app-existence guard (added alongside the
	// publishable-key fix) accepts the constant ID used across tests.
	parsedAppID, parseErr := id.ParseAppID("aapp_01jf0000000000000000000000")
	require.NoError(t, parseErr)
	now := time.Now()
	require.NoError(t, s.CreateApp(context.Background(), &app.App{
		ID:             parsedAppID,
		Name:           "Platform",
		Slug:           "platform",
		PublishableKey: "pk_test_authsome_root_default",
		IsPlatform:     true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}))

	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	cfg := testEngineConfig()

	allOpts := append([]authsome.Option{
		authsome.WithStore(s),
		authsome.WithWarden(w),
		authsome.WithChronicle(bridge.NewMemoryChronicle()),
		authsome.WithDisableMigrate(),
		authsome.WithConfig(cfg),
		authsome.WithAppID("aapp_01jf0000000000000000000000"),
	}, opts...)
	eng, err := authsome.NewEngine(allOpts...)
	require.NoError(t, err)
	require.NoError(t, eng.Start(context.Background()))

	// Phase 2A flipped SettingRequireEmailVerification's default to true.
	// Tests that don't exercise the verification gate use this helper to
	// restore the pre-flip default at global scope.
	secutil.RelaxAuthDefaults(t, eng)

	return eng, s
}

func TestNewEngine_RequiresStore(t *testing.T) {
	_, err := authsome.NewEngine()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "store is required")
}

func TestNewEngine_DefaultConfig(t *testing.T) {
	eng, _ := newTestEngine(t)

	cfg := eng.Config()
	assert.Equal(t, "/authsome", cfg.BasePath)
	assert.Equal(t, 12, cfg.Password.MinLength)
	assert.True(t, cfg.Password.RequireUppercase)
	assert.True(t, cfg.Password.RequireLowercase)
	assert.True(t, cfg.Password.RequireDigit)
	assert.False(t, cfg.Password.RequireSpecial) // Default is false
}

func TestNewEngine_WithOptions(t *testing.T) {
	eng, _ := newTestEngine(t,
		authsome.WithAppID("test-app"),
		authsome.WithBasePath("/custom/auth"),
		authsome.WithDebug(true),
	)

	assert.Equal(t, "test-app", eng.Config().AppID)
	assert.Equal(t, "/custom/auth", eng.Config().BasePath)
	assert.True(t, eng.Config().Debug)
}

func TestEngine_StartStop(t *testing.T) {
	eng, _ := newTestEngine(t)
	ctx := context.Background()

	// Start should succeed
	err := eng.Start(ctx)
	require.NoError(t, err)

	// Start again should be idempotent
	err = eng.Start(ctx)
	require.NoError(t, err)

	// Stop should succeed
	err = eng.Stop(ctx)
	require.NoError(t, err)

	// Stop again should be idempotent
	err = eng.Stop(ctx)
	require.NoError(t, err)
}

func TestEngine_Accessors(t *testing.T) {
	eng, s := newTestEngine(t)

	assert.NotNil(t, eng.Store())
	// The engine decorates the store it was given (session roles are stamped
	// on the way to CreateSession), so the accessor hands back a wrapper.
	// Unwrap to assert it is still the backend this test passed in.
	assert.Equal(t, s, authsome.UnwrapStore(eng.Store()))
	assert.NotNil(t, eng.Plugins())
	assert.NotNil(t, eng.Hooks())
	assert.NotNil(t, eng.Strategies())
	assert.NotNil(t, eng.Logger())

	// Optional bridges should be nil by default. Chronicle and the authorizer
	// are required, so they are always present.
	assert.NotNil(t, eng.Chronicle())
	assert.NotNil(t, eng.Authorizer()) // Warden is required and sets the authorizer
	assert.Nil(t, eng.KeyManager())
	assert.Nil(t, eng.Relay())

	// First-class engines should be nil by default
	assert.Nil(t, eng.Keysmith())
}

func TestEngine_WithBridges(t *testing.T) {
	eng, _ := newTestEngine(t,
		authsome.WithAuthorizer(nil),
		authsome.WithKeyManager(nil),
		authsome.WithEventRelay(nil),
	)

	// They're nil because we passed nil
	assert.Nil(t, eng.Authorizer())
	assert.Nil(t, eng.KeyManager())
	assert.Nil(t, eng.Relay())
}

func TestEngine_NilChronicleIsRefused(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	_, err = authsome.NewEngine(
		authsome.WithStore(s),
		authsome.WithWarden(w),
		authsome.WithChronicle(nil),
		authsome.WithDisableMigrate(),
	)
	require.ErrorIs(t, err, authsome.ErrChronicleRequired)
}

func TestEngine_Metrics(t *testing.T) {
	eng, _ := newTestEngine(t)

	m := eng.Metrics()
	assert.Equal(t, 0, m.PluginsLoaded)
	assert.Equal(t, 0, m.Strategies)
}

func TestEngine_Keysmith_NilByDefault(t *testing.T) {
	eng, _ := newTestEngine(t)
	assert.Nil(t, eng.Keysmith())
}

func TestEngine_WithKeysmith(t *testing.T) {
	ksStore := ksmemory.New()
	ksEng, err := keysmith.NewEngine(keysmith.WithStore(ksStore))
	require.NoError(t, err)

	eng, _ := newTestEngine(t, authsome.WithKeysmith(ksEng))

	// First-class engine should be set
	assert.NotNil(t, eng.Keysmith())
	assert.Equal(t, ksEng, eng.Keysmith())

	// Bridge should also be set for backward compat
	assert.NotNil(t, eng.KeyManager())
}

func TestEngine_APIKeyStore_WithKeysmith(t *testing.T) {
	ksStore := ksmemory.New()
	ksEng, err := keysmith.NewEngine(keysmith.WithStore(ksStore))
	require.NoError(t, err)

	eng, _ := newTestEngine(t, authsome.WithKeysmith(ksEng))

	// APIKeyStore should return a KeysmithStore
	store := eng.APIKeyStore()
	assert.NotNil(t, store)
	_, ok := store.(*apikey.KeysmithStore)
	assert.True(t, ok, "APIKeyStore should return *apikey.KeysmithStore when Keysmith is present")
}

func TestEngine_APIKeyStore_FallbackToComposite(t *testing.T) {
	eng, s := newTestEngine(t)

	// APIKeyStore should return the composite store (which implements apikey.Store)
	store := eng.APIKeyStore()
	assert.NotNil(t, store)
	assert.Equal(t, s, authsome.UnwrapStore(store),
		"APIKeyStore should return composite store when Keysmith is absent")
}

// ──────────────────────────────────────────────────
// EnsureMigrated, requireStarted, HasUsers
// ──────────────────────────────────────────────────

func TestEngine_EnsureMigrated_Idempotent(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	eng, err := authsome.NewEngine(authsome.WithStore(s), authsome.WithWarden(w), authsome.WithChronicle(bridge.NewMemoryChronicle()), authsome.WithDisableMigrate())
	require.NoError(t, err)

	// EnsureMigrated should succeed (no-op when DisableMigrate is set)
	require.NoError(t, eng.EnsureMigrated(context.Background()))

	// Calling again should also succeed (idempotent)
	require.NoError(t, eng.EnsureMigrated(context.Background()))

	// Start should still succeed after EnsureMigrated was called
	require.NoError(t, eng.Start(context.Background()))
}

func TestEngine_RequireStarted_SignUp(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	eng, err := authsome.NewEngine(authsome.WithStore(s), authsome.WithWarden(w), authsome.WithChronicle(bridge.NewMemoryChronicle()), authsome.WithDisableMigrate())
	require.NoError(t, err)

	// SignUp before Start should return ErrNotStarted
	_, _, err = eng.SignUp(context.Background(), &account.SignUpRequest{
		Email:    "test@example.com",
		Password: "SecureP@ss123",
	})
	assert.ErrorIs(t, err, authsome.ErrNotStarted)

	// After Start, SignUp should proceed (may fail for other reasons, but not ErrNotStarted)
	require.NoError(t, eng.Start(context.Background()))
	_, _, err = eng.SignUp(context.Background(), &account.SignUpRequest{
		Email:    "test@example.com",
		Password: "SecureP@ss123",
	})
	assert.NotErrorIs(t, err, authsome.ErrNotStarted)
}

func TestEngine_RequireStarted_SignIn(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	eng, err := authsome.NewEngine(authsome.WithStore(s), authsome.WithWarden(w), authsome.WithChronicle(bridge.NewMemoryChronicle()), authsome.WithDisableMigrate())
	require.NoError(t, err)

	// SignIn before Start should return ErrNotStarted
	_, _, err = eng.SignIn(context.Background(), &account.SignInRequest{
		Email:    "test@example.com",
		Password: "SecureP@ss123",
	})
	assert.ErrorIs(t, err, authsome.ErrNotStarted)
}

func TestEngine_HasUsers_BeforeStart(t *testing.T) {
	s := memory.New()
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	eng, err := authsome.NewEngine(authsome.WithStore(s), authsome.WithWarden(w), authsome.WithChronicle(bridge.NewMemoryChronicle()), authsome.WithDisableMigrate())
	require.NoError(t, err)

	// HasUsers should return false before Start (engine not started guard)
	assert.False(t, eng.HasUsers(context.Background()))
}

// testEngineConfig is DefaultConfig with password hashing dropped to the
// cheapest bcrypt cost.
//
// Production runs cost 12. Under -race that is seconds per hash, and this
// package signs in often enough that the hashing alone ran the package past
// the ten minute per-package timeout in CI. Nothing here asserts on the cost;
// the tests check that the right password verifies and the wrong one does not,
// which MinCost answers the same way. Anything that does care sets its own
// policy explicitly, as account/service_test.go does.
func testEngineConfig() authsome.Config {
	cfg := authsome.DefaultConfig()
	cfg.Password.BcryptCost = bcrypt.MinCost

	return cfg
}

func TestNewEngineRequiresChronicle(t *testing.T) {
	w, err := warden.NewEngine(warden.WithStore(wardenmem.New()))
	require.NoError(t, err)
	_, err = authsome.NewEngine(
		authsome.WithStore(memory.New()),
		authsome.WithWarden(w),
		authsome.WithDisableMigrate(),
	)
	require.ErrorIs(t, err, authsome.ErrChronicleRequired)
}
