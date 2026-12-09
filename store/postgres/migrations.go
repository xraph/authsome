package postgres

import (
	"context"
	"fmt"

	"github.com/xraph/grove/migrate"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/user"
)

// Migrations is the grove migration group for the AuthSome store.
// It can be registered with the grove extension for orchestrated migration
// management (locking, version tracking, rollback support).
var Migrations = migrate.NewGroup("authsome")

// appIDForeignKeyTables lists every core table whose app_id column references
// authsome_apps(id). The "cascade_app_id_foreign_keys" migration recreates
// each of these foreign keys ON DELETE CASCADE so deleting an app removes all
// of its children. Plugin-owned tables (e.g. the oauth2 provider's) carry
// their own cascade migration in the plugin's migration group.
var appIDForeignKeyTables = []string{
	"authsome_users",
	"authsome_sessions",
	"authsome_verifications",
	"authsome_password_resets",
	"authsome_organizations",
	"authsome_devices",
	"authsome_webhooks",
	"authsome_notifications",
	"authsome_api_keys",
	"authsome_passkey_credentials",
	"authsome_oauth_connections",
	"authsome_sso_connections",
	"authsome_environments",
	"authsome_form_configs",
	"authsome_user_emails",
}

// userIDForeignKeyCascades lists foreign keys that reference authsome_users(id)
// on tables that have no app_id column of their own, so they are NOT covered by
// appIDForeignKeyTables. The app cascade hard-deletes users, which would trip
// these NO ACTION checks (members/invitations are only removed via their org's
// cascade; mfa_enrollments has no cascade path at all). Recreating them ON
// DELETE CASCADE lets the user delete unwind them directly. This only ever
// fires during app deletion, since DeleteUser is a soft delete.
var userIDForeignKeyCascades = []struct{ table, column string }{
	{"authsome_members", "user_id"},
	{"authsome_invitations", "inviter_id"},
	{"authsome_mfa_enrollments", "user_id"},
}

func init() {
	Migrations.MustRegister(
		// Migration 1: Initial schema (11 tables: apps, users, sessions,
		// verifications, password_resets, organizations, members, invitations,
		// teams, devices, webhooks, notifications)
		&migrate.Migration{
			Name:    "create_initial_schema",
			Version: "20240101000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_apps (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    slug        TEXT NOT NULL,
    logo        TEXT NOT NULL DEFAULT '',
    is_platform BOOLEAN NOT NULL DEFAULT FALSE,
    metadata    JSONB DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_apps_slug
    ON authsome_apps (slug);

CREATE TABLE IF NOT EXISTS authsome_users (
    id               TEXT PRIMARY KEY,
    app_id           TEXT NOT NULL REFERENCES authsome_apps(id),
    email            TEXT NOT NULL,
    email_verified   BOOLEAN NOT NULL DEFAULT FALSE,
    name             TEXT NOT NULL DEFAULT '',
    image            TEXT NOT NULL DEFAULT '',
    username         TEXT NOT NULL DEFAULT '',
    display_username TEXT NOT NULL DEFAULT '',
    phone            TEXT NOT NULL DEFAULT '',
    phone_verified   BOOLEAN NOT NULL DEFAULT FALSE,
    password_hash    TEXT NOT NULL DEFAULT '',
    banned           BOOLEAN NOT NULL DEFAULT FALSE,
    ban_reason       TEXT NOT NULL DEFAULT '',
    ban_expires      TIMESTAMPTZ,
    metadata         JSONB DEFAULT '{}',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at       TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_users_email
    ON authsome_users (app_id, email) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_users_username
    ON authsome_users (app_id, username) WHERE deleted_at IS NULL AND username != '';
CREATE INDEX IF NOT EXISTS idx_authsome_users_app
    ON authsome_users (app_id, created_at DESC);

CREATE TABLE IF NOT EXISTS authsome_sessions (
    id                        TEXT PRIMARY KEY,
    app_id                    TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id                   TEXT NOT NULL REFERENCES authsome_users(id),
    org_id                    TEXT NOT NULL DEFAULT '',
    token                     TEXT NOT NULL,
    refresh_token             TEXT NOT NULL,
    ip_address                TEXT NOT NULL DEFAULT '',
    user_agent                TEXT NOT NULL DEFAULT '',
    device_id                 TEXT NOT NULL DEFAULT '',
    expires_at                TIMESTAMPTZ NOT NULL,
    refresh_token_expires_at  TIMESTAMPTZ NOT NULL,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sessions_token
    ON authsome_sessions (token);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sessions_refresh_token
    ON authsome_sessions (refresh_token);
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_user
    ON authsome_sessions (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_expires
    ON authsome_sessions (expires_at);

CREATE TABLE IF NOT EXISTS authsome_verifications (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    token      TEXT NOT NULL,
    type       TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_verifications_token
    ON authsome_verifications (token);

CREATE TABLE IF NOT EXISTS authsome_password_resets (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    token      TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_password_resets_token
    ON authsome_password_resets (token);

CREATE TABLE IF NOT EXISTS authsome_organizations (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    name       TEXT NOT NULL,
    slug       TEXT NOT NULL,
    logo       TEXT NOT NULL DEFAULT '',
    metadata   JSONB DEFAULT '{}',
    created_by TEXT NOT NULL REFERENCES authsome_users(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_organizations_slug
    ON authsome_organizations (app_id, slug);
CREATE INDEX IF NOT EXISTS idx_authsome_organizations_app
    ON authsome_organizations (app_id, created_at DESC);

CREATE TABLE IF NOT EXISTS authsome_members (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES authsome_organizations(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    role       TEXT NOT NULL DEFAULT 'member',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_members_user_org
    ON authsome_members (user_id, org_id);
CREATE INDEX IF NOT EXISTS idx_authsome_members_org
    ON authsome_members (org_id);

CREATE TABLE IF NOT EXISTS authsome_invitations (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES authsome_organizations(id) ON DELETE CASCADE,
    email      TEXT NOT NULL,
    role       TEXT NOT NULL DEFAULT 'member',
    inviter_id TEXT NOT NULL REFERENCES authsome_users(id),
    status     TEXT NOT NULL DEFAULT 'pending',
    token      TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_invitations_token
    ON authsome_invitations (token);
CREATE INDEX IF NOT EXISTS idx_authsome_invitations_org
    ON authsome_invitations (org_id, status);

CREATE TABLE IF NOT EXISTS authsome_teams (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL REFERENCES authsome_organizations(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    slug       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_teams_slug
    ON authsome_teams (org_id, slug);
CREATE INDEX IF NOT EXISTS idx_authsome_teams_org
    ON authsome_teams (org_id);

CREATE TABLE IF NOT EXISTS authsome_devices (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES authsome_users(id),
    app_id       TEXT NOT NULL REFERENCES authsome_apps(id),
    name         TEXT NOT NULL DEFAULT '',
    type         TEXT NOT NULL DEFAULT '',
    browser      TEXT NOT NULL DEFAULT '',
    os           TEXT NOT NULL DEFAULT '',
    ip_address   TEXT NOT NULL DEFAULT '',
    fingerprint  TEXT NOT NULL DEFAULT '',
    trusted      BOOLEAN NOT NULL DEFAULT FALSE,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_authsome_devices_user
    ON authsome_devices (user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_devices_fingerprint
    ON authsome_devices (user_id, fingerprint) WHERE fingerprint != '';

CREATE TABLE IF NOT EXISTS authsome_webhooks (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    url        TEXT NOT NULL,
    events     JSONB NOT NULL DEFAULT '[]',
    secret     TEXT NOT NULL DEFAULT '',
    active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_authsome_webhooks_app
    ON authsome_webhooks (app_id, active);

CREATE TABLE IF NOT EXISTS authsome_notifications (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    type       TEXT NOT NULL,
    channel    TEXT NOT NULL,
    subject    TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL DEFAULT '',
    sent       BOOLEAN NOT NULL DEFAULT FALSE,
    sent_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_authsome_notifications_user
    ON authsome_notifications (user_id, created_at DESC);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP TABLE IF EXISTS authsome_notifications;
DROP TABLE IF EXISTS authsome_webhooks;
DROP TABLE IF EXISTS authsome_devices;
DROP TABLE IF EXISTS authsome_teams;
DROP TABLE IF EXISTS authsome_invitations;
DROP TABLE IF EXISTS authsome_members;
DROP TABLE IF EXISTS authsome_organizations;
DROP TABLE IF EXISTS authsome_password_resets;
DROP TABLE IF EXISTS authsome_verifications;
DROP TABLE IF EXISTS authsome_sessions;
DROP TABLE IF EXISTS authsome_users;
DROP TABLE IF EXISTS authsome_apps;
`)
				return err
			},
		},

		// Migration 2: API keys table
		&migrate.Migration{
			Name:    "create_api_keys",
			Version: "20240101000002",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_api_keys (
    id           TEXT PRIMARY KEY,
    app_id       TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id      TEXT NOT NULL REFERENCES authsome_users(id),
    name         TEXT NOT NULL,
    key_hash     TEXT NOT NULL,
    key_prefix   TEXT NOT NULL,
    scopes       TEXT NOT NULL DEFAULT '',
    expires_at   TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    revoked      BOOLEAN NOT NULL DEFAULT FALSE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_app
    ON authsome_api_keys (app_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_user
    ON authsome_api_keys (app_id, user_id, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_api_keys_prefix
    ON authsome_api_keys (app_id, key_prefix);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_api_keys_hash
    ON authsome_api_keys (key_hash);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_api_keys`)
				return err
			},
		},

		// Migration 3: Plugin tables (MFA enrollments, Passkey credentials, OAuth connections)
		&migrate.Migration{
			Name:    "create_plugin_tables",
			Version: "20240101000003",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_mfa_enrollments (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    method     TEXT NOT NULL,
    secret     TEXT NOT NULL,
    verified   BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_mfa_enrollments_user_method
    ON authsome_mfa_enrollments (user_id, method);
CREATE INDEX IF NOT EXISTS idx_authsome_mfa_enrollments_user
    ON authsome_mfa_enrollments (user_id);

CREATE TABLE IF NOT EXISTS authsome_passkey_credentials (
    id               TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL REFERENCES authsome_users(id),
    app_id           TEXT NOT NULL REFERENCES authsome_apps(id),
    credential_id    BYTEA NOT NULL,
    public_key       BYTEA NOT NULL,
    attestation_type TEXT NOT NULL DEFAULT 'none',
    transport        TEXT NOT NULL DEFAULT '',
    sign_count       INTEGER NOT NULL DEFAULT 0,
    aaguid           BYTEA,
    display_name     TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_passkey_credentials_cred_id
    ON authsome_passkey_credentials (credential_id);
CREATE INDEX IF NOT EXISTS idx_authsome_passkey_credentials_user
    ON authsome_passkey_credentials (user_id);

CREATE TABLE IF NOT EXISTS authsome_oauth_connections (
    id               TEXT PRIMARY KEY,
    app_id           TEXT NOT NULL REFERENCES authsome_apps(id),
    user_id          TEXT NOT NULL REFERENCES authsome_users(id),
    provider         TEXT NOT NULL,
    provider_user_id TEXT NOT NULL,
    email            TEXT NOT NULL DEFAULT '',
    access_token     TEXT NOT NULL DEFAULT '',
    refresh_token    TEXT NOT NULL DEFAULT '',
    expires_at       TIMESTAMPTZ,
    metadata         JSONB DEFAULT '{}',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_oauth_connections_provider
    ON authsome_oauth_connections (provider, provider_user_id);
CREATE INDEX IF NOT EXISTS idx_authsome_oauth_connections_user
    ON authsome_oauth_connections (user_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP TABLE IF EXISTS authsome_oauth_connections;
DROP TABLE IF EXISTS authsome_passkey_credentials;
DROP TABLE IF EXISTS authsome_mfa_enrollments;
`)
				return err
			},
		},

		// Migration 4: MFA recovery codes table
		&migrate.Migration{
			Name:    "create_mfa_recovery_codes",
			Version: "20240101000004",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_mfa_recovery_codes (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES authsome_users(id) ON DELETE CASCADE,
    code_hash  TEXT NOT NULL,
    used       BOOLEAN NOT NULL DEFAULT FALSE,
    used_at    TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_authsome_mfa_recovery_codes_user
    ON authsome_mfa_recovery_codes (user_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_mfa_recovery_codes`)
				return err
			},
		},

		// Migration 5: Add impersonated_by column to sessions
		&migrate.Migration{
			Name:    "add_session_impersonation",
			Version: "20240101000005",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS impersonated_by TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS impersonated_by;
`)
				return err
			},
		},

		// Migration 6: SSO connections table
		&migrate.Migration{
			Name:    "create_sso_connections",
			Version: "20240101000006",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_sso_connections (
    id           TEXT PRIMARY KEY,
    app_id       TEXT NOT NULL REFERENCES authsome_apps(id),
    org_id       TEXT NOT NULL DEFAULT '',
    provider     TEXT NOT NULL,
    protocol     TEXT NOT NULL,
    domain       TEXT NOT NULL,
    metadata_url TEXT NOT NULL DEFAULT '',
    client_id    TEXT NOT NULL DEFAULT '',
    issuer       TEXT NOT NULL DEFAULT '',
    active       BOOLEAN NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sso_connections_domain
    ON authsome_sso_connections (app_id, domain) WHERE active = TRUE;
CREATE INDEX IF NOT EXISTS idx_authsome_sso_connections_app
    ON authsome_sso_connections (app_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_sso_connections_provider
    ON authsome_sso_connections (app_id, provider) WHERE active = TRUE;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_sso_connections`)
				return err
			},
		},

		// Migration 7: Environments table + env_id columns on all scoped tables.
		// Creates a default "Production" environment per app and backfills env_id.
		&migrate.Migration{
			Name:    "create_environments",
			Version: "20240101000007",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				// Step 1: Create environments table.
				if _, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_environments (
    id          TEXT PRIMARY KEY,
    app_id      TEXT NOT NULL REFERENCES authsome_apps(id),
    name        TEXT NOT NULL,
    slug        TEXT NOT NULL,
    type        TEXT NOT NULL CHECK (type IN ('development', 'staging', 'production')),
    is_default  BOOLEAN NOT NULL DEFAULT FALSE,
    color       TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    settings    JSONB DEFAULT NULL,
    cloned_from TEXT NOT NULL DEFAULT '',
    metadata    JSONB DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_environments_slug
    ON authsome_environments (app_id, slug);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_environments_default
    ON authsome_environments (app_id) WHERE is_default = TRUE;
CREATE INDEX IF NOT EXISTS idx_authsome_environments_app
    ON authsome_environments (app_id, created_at DESC);
`); err != nil {
					return fmt.Errorf("create environments table: %w", err)
				}

				// Step 2: Create default "Production" environment for each existing app.
				rows, err := exec.Query(ctx, "SELECT id FROM authsome_apps")
				if err != nil {
					return fmt.Errorf("list apps for backfill: %w", err)
				}
				defer rows.Close()

				var appIDs []string
				for rows.Next() {
					var aID string
					if err := rows.Scan(&aID); err != nil {
						return fmt.Errorf("scan app row: %w", err)
					}
					appIDs = append(appIDs, aID)
				}
				if err := rows.Err(); err != nil {
					return fmt.Errorf("iterate apps: %w", err)
				}

				for _, aID := range appIDs {
					envID := id.NewEnvironmentID()
					if _, err := exec.Exec(ctx,
						`INSERT INTO authsome_environments (id, app_id, name, slug, type, is_default, color)
						 VALUES ($1, $2, 'Production', 'production', 'production', TRUE, '#ef4444')`,
						envID.String(), aID,
					); err != nil {
						return fmt.Errorf("create default env for app %s: %w", aID, err)
					}
				}

				// Step 3: Add nullable env_id columns to all scoped tables.
				tables := []string{
					"authsome_users",
					"authsome_sessions",
					"authsome_organizations",
					"authsome_webhooks",
					"authsome_api_keys",
					"authsome_notifications",
					"authsome_devices",
					"authsome_verifications",
					"authsome_password_resets",
					"authsome_sso_connections",
				}
				for _, t := range tables {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %s ADD COLUMN IF NOT EXISTS env_id TEXT`, t,
					)); err != nil {
						return fmt.Errorf("add env_id to %s: %w", t, err)
					}
				}

				// Step 4: Backfill env_id from app's default environment.
				for _, t := range tables {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`UPDATE %s AS tbl SET env_id = (
							SELECT e.id FROM authsome_environments e
							WHERE e.app_id = tbl.app_id AND e.is_default = TRUE
						) WHERE tbl.env_id IS NULL`, t,
					)); err != nil {
						return fmt.Errorf("backfill env_id for %s: %w", t, err)
					}
				}

				// Step 5: Make env_id NOT NULL and add FK constraints.
				for _, t := range tables {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %s ALTER COLUMN env_id SET NOT NULL`, t,
					)); err != nil {
						return fmt.Errorf("set env_id NOT NULL on %s: %w", t, err)
					}
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %s ADD CONSTRAINT fk_%s_env
						 FOREIGN KEY (env_id) REFERENCES authsome_environments(id)`,
						t, t,
					)); err != nil {
						return fmt.Errorf("add env FK on %s: %w", t, err)
					}
				}

				// Step 6: Drop old unique indexes and recreate with env_id.
				if _, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_users_email;
CREATE UNIQUE INDEX idx_authsome_users_email
    ON authsome_users (app_id, env_id, email) WHERE deleted_at IS NULL;

DROP INDEX IF EXISTS idx_authsome_users_username;
CREATE UNIQUE INDEX idx_authsome_users_username
    ON authsome_users (app_id, env_id, username) WHERE deleted_at IS NULL AND username != '';

DROP INDEX IF EXISTS idx_authsome_organizations_slug;
CREATE UNIQUE INDEX idx_authsome_organizations_slug
    ON authsome_organizations (app_id, env_id, slug);

DROP INDEX IF EXISTS idx_authsome_sso_connections_domain;
CREATE UNIQUE INDEX idx_authsome_sso_connections_domain
    ON authsome_sso_connections (app_id, env_id, domain) WHERE active = TRUE;
`); err != nil {
					return fmt.Errorf("recreate unique indexes: %w", err)
				}

				// Step 7: Add env-scoped lookup indexes.
				if _, err := exec.Exec(ctx, `
CREATE INDEX IF NOT EXISTS idx_authsome_users_env
    ON authsome_users (env_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_env
    ON authsome_sessions (env_id);
CREATE INDEX IF NOT EXISTS idx_authsome_organizations_env
    ON authsome_organizations (env_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_webhooks_env
    ON authsome_webhooks (env_id, active);
CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_env
    ON authsome_api_keys (env_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_authsome_devices_env
    ON authsome_devices (env_id);
CREATE INDEX IF NOT EXISTS idx_authsome_notifications_env
    ON authsome_notifications (env_id);
CREATE INDEX IF NOT EXISTS idx_authsome_sso_connections_env
    ON authsome_sso_connections (env_id);
`); err != nil {
					return fmt.Errorf("create env indexes: %w", err)
				}

				return nil
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Remove env_id columns and indexes (best-effort).
				tables := []string{
					"authsome_users",
					"authsome_sessions",
					"authsome_organizations",
					"authsome_webhooks",
					"authsome_api_keys",
					"authsome_notifications",
					"authsome_devices",
					"authsome_verifications",
					"authsome_password_resets",
					"authsome_sso_connections",
				}
				for _, t := range tables {
					_, _ = exec.Exec(ctx, fmt.Sprintf( //nolint:errcheck // best-effort migration
						`ALTER TABLE %s DROP CONSTRAINT IF EXISTS fk_%s_env`, t, t,
					))
					_, _ = exec.Exec(ctx, fmt.Sprintf( //nolint:errcheck // best-effort migration
						`ALTER TABLE %s DROP COLUMN IF EXISTS env_id`, t,
					))
				}

				// Restore original unique indexes.
				//nolint:errcheck // best-effort migration
				_, _ = exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_users_email;
CREATE UNIQUE INDEX idx_authsome_users_email
    ON authsome_users (app_id, email) WHERE deleted_at IS NULL;

DROP INDEX IF EXISTS idx_authsome_users_username;
CREATE UNIQUE INDEX idx_authsome_users_username
    ON authsome_users (app_id, username) WHERE deleted_at IS NULL AND username != '';

DROP INDEX IF EXISTS idx_authsome_organizations_slug;
CREATE UNIQUE INDEX idx_authsome_organizations_slug
    ON authsome_organizations (app_id, slug);

DROP INDEX IF EXISTS idx_authsome_sso_connections_domain;
CREATE UNIQUE INDEX idx_authsome_sso_connections_domain
    ON authsome_sso_connections (app_id, domain) WHERE active = TRUE;
`)

				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_environments`)
				return err
			},
		},
		// Migration 8: Form configs and branding configs tables.
		&migrate.Migration{
			Name:    "create_form_and_branding_configs",
			Version: "20240101000008",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_form_configs (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    form_type  TEXT NOT NULL DEFAULT 'signup',
    fields     JSONB NOT NULL DEFAULT '[]',
    active     BOOLEAN NOT NULL DEFAULT TRUE,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_form_configs_app_type
    ON authsome_form_configs (app_id, form_type);

CREATE TABLE IF NOT EXISTS authsome_branding_configs (
    id               TEXT PRIMARY KEY,
    org_id           TEXT NOT NULL,
    app_id           TEXT NOT NULL,
    logo_url         TEXT NOT NULL DEFAULT '',
    primary_color    TEXT NOT NULL DEFAULT '',
    background_color TEXT NOT NULL DEFAULT '',
    accent_color     TEXT NOT NULL DEFAULT '',
    font_family      TEXT NOT NULL DEFAULT '',
    custom_css       TEXT NOT NULL DEFAULT '',
    company_name     TEXT NOT NULL DEFAULT '',
    tagline          TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_branding_configs_org
    ON authsome_branding_configs (org_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP TABLE IF EXISTS authsome_branding_configs;
DROP TABLE IF EXISTS authsome_form_configs;
`)
				return err
			},
		},

		// Migration 9: Per-app session configuration
		&migrate.Migration{
			Name:    "create_app_session_configs",
			Version: "20240101000009",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_app_session_configs (
    id                        TEXT PRIMARY KEY,
    app_id                    TEXT NOT NULL,
    token_ttl_seconds         INTEGER,
    refresh_token_ttl_seconds INTEGER,
    max_active_sessions       INTEGER,
    rotate_refresh_token      BOOLEAN,
    bind_to_ip                BOOLEAN,
    bind_to_device            BOOLEAN,
    token_format              TEXT NOT NULL DEFAULT '',
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_app_session_configs_app
    ON authsome_app_session_configs (app_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_app_session_configs;`)
				return err
			},
		},
		// Migration 10: Rename name to first_name + last_name
		&migrate.Migration{
			Name:    "rename_user_name_to_first_last",
			Version: "20240101000010",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_users RENAME COLUMN name TO first_name;
ALTER TABLE authsome_users ADD COLUMN IF NOT EXISTS last_name TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_users DROP COLUMN IF EXISTS last_name;
ALTER TABLE authsome_users RENAME COLUMN first_name TO name;
`)
				return err
			},
		},
		// Migration 11: Add public_key and public_key_prefix columns to API keys
		&migrate.Migration{
			Name:    "add_api_key_public_key",
			Version: "20240101000011",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_api_keys ADD COLUMN IF NOT EXISTS public_key TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_api_keys ADD COLUMN IF NOT EXISTS public_key_prefix TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_public_key ON authsome_api_keys (app_id, public_key);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_api_keys_public_key;
ALTER TABLE authsome_api_keys DROP COLUMN IF EXISTS public_key_prefix;
ALTER TABLE authsome_api_keys DROP COLUMN IF EXISTS public_key;
`)
				return err
			},
		},

		// Migration 12: Add publishable_key column to apps table
		&migrate.Migration{
			Name:    "add_app_publishable_key",
			Version: "20240101000012",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_apps ADD COLUMN IF NOT EXISTS publishable_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_apps_publishable_key
    ON authsome_apps (publishable_key) WHERE publishable_key != '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_apps_publishable_key;
ALTER TABLE authsome_apps DROP COLUMN IF EXISTS publishable_key;
`)
				return err
			},
		},

		// Migration 13: Add last_activity_at column to sessions table for sliding session extension.
		&migrate.Migration{
			Name:    "add_session_last_activity_at",
			Version: "20240101000013",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN IF NOT EXISTS last_activity_at TIMESTAMPTZ;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS last_activity_at;
`)
				return err
			},
		},

		// Migration 14: Create settings and app_client_configs tables.
		&migrate.Migration{
			Name:    "create_settings_and_app_client_configs",
			Version: "20240101000014",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_settings (
    id          TEXT PRIMARY KEY,
    key         TEXT NOT NULL,
    value       JSONB DEFAULT '{}',
    scope       TEXT NOT NULL DEFAULT 'global',
    scope_id    TEXT NOT NULL DEFAULT '',
    app_id      TEXT NOT NULL DEFAULT '',
    org_id      TEXT NOT NULL DEFAULT '',
    enforced    BOOLEAN NOT NULL DEFAULT FALSE,
    namespace   TEXT NOT NULL DEFAULT '',
    version     BIGINT NOT NULL DEFAULT 1,
    updated_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_settings_key_scope
    ON authsome_settings (key, scope, scope_id);
CREATE INDEX IF NOT EXISTS idx_authsome_settings_namespace
    ON authsome_settings (namespace) WHERE namespace != '';

CREATE TABLE IF NOT EXISTS authsome_app_client_configs (
    id                  TEXT PRIMARY KEY,
    app_id              TEXT NOT NULL UNIQUE,
    password_enabled    BOOLEAN,
    passkey_enabled     BOOLEAN,
    magic_link_enabled  BOOLEAN,
    mfa_enabled         BOOLEAN,
    sso_enabled         BOOLEAN,
    social_enabled      BOOLEAN,
    social_providers    JSONB DEFAULT '[]',
    mfa_methods         JSONB DEFAULT '[]',
    app_name            TEXT,
    logo_url            TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP TABLE IF EXISTS authsome_app_client_configs;
DROP TABLE IF EXISTS authsome_settings;
`)
				return err
			},
		},

		// Migration 15: Add waitlist_enabled column to app_client_configs.
		&migrate.Migration{
			Name:    "add_waitlist_enabled_to_client_config",
			Version: "20260322000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN IF NOT EXISTS waitlist_enabled BOOLEAN;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN IF EXISTS waitlist_enabled;`)
				return err
			},
		},
		// Migration 16: Add require_email_verification column to app_client_configs.
		&migrate.Migration{
			Name:    "add_require_email_verification_to_client_config",
			Version: "20260324000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN IF NOT EXISTS require_email_verification BOOLEAN;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN IF EXISTS require_email_verification;`)
				return err
			},
		},
		// Migration 17: Add signup_enabled column to app_client_configs.
		&migrate.Migration{
			Name:    "add_signup_enabled_to_client_config",
			Version: "20260330000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN IF NOT EXISTS signup_enabled BOOLEAN;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN IF EXISTS signup_enabled;`)
				return err
			},
		},
		// Migration 18: Add mfa_required column to app_client_configs.
		&migrate.Migration{
			Name:    "add_mfa_required_to_client_config",
			Version: "20260502000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN IF NOT EXISTS mfa_required BOOLEAN;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN IF EXISTS mfa_required;`)
				return err
			},
		},
		// Migration 19: Add family_id column to sessions for refresh-token
		// replay detection (groups sessions descended from a single sign-in).
		&migrate.Migration{
			Name:    "add_session_family_id",
			Version: "20260502000002",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS family_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_family_id
    ON authsome_sessions (family_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_sessions_family_id;
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS family_id;
`)
				return err
			},
		},
		// Migration 20: Create authsome_revoked_refresh_tokens table for
		// refresh-token replay detection.
		&migrate.Migration{
			Name:    "create_revoked_refresh_tokens",
			Version: "20260502000003",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_revoked_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    family_id  TEXT NOT NULL,
    revoked_at TIMESTAMPTZ NOT NULL,
    reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_authsome_revoked_refresh_tokens_family_id
    ON authsome_revoked_refresh_tokens (family_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_revoked_refresh_tokens;`)
				return err
			},
		},
		// Migration 21: User emails table (multiple emails per account).
		// Each user owns >=1 email; exactly one is primary and mirrors
		// authsome_users.email/email_verified. Addresses are unique per
		// (app_id, env_id, email) so an address belongs to one account.
		// Backfills one primary row per existing user with a non-empty email.
		&migrate.Migration{
			Name:    "create_user_emails",
			Version: "20260601000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_user_emails (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES authsome_users(id),
    app_id     TEXT NOT NULL REFERENCES authsome_apps(id),
    env_id     TEXT NOT NULL REFERENCES authsome_environments(id),
    email      TEXT NOT NULL,
    verified   BOOLEAN NOT NULL DEFAULT FALSE,
    is_primary BOOLEAN NOT NULL DEFAULT FALSE,
    source     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_user_emails_unique
    ON authsome_user_emails (app_id, env_id, email) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_user_emails_primary
    ON authsome_user_emails (user_id) WHERE is_primary = TRUE AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_authsome_user_emails_user
    ON authsome_user_emails (user_id) WHERE deleted_at IS NULL;
`); err != nil {
					return fmt.Errorf("create user_emails table: %w", err)
				}

				// Backfill: one primary row per existing non-deleted user that
				// has an email. IDs are generated in Go (prefixed TypeIDs).
				rows, err := exec.Query(ctx,
					`SELECT id, app_id, env_id, email, email_verified FROM authsome_users WHERE deleted_at IS NULL AND email != ''`)
				if err != nil {
					return fmt.Errorf("list users for email backfill: %w", err)
				}
				defer rows.Close()

				type seed struct {
					userID, appID, envID, email string
					verified                    bool
				}
				var seeds []seed
				for rows.Next() {
					var sd seed
					if err := rows.Scan(&sd.userID, &sd.appID, &sd.envID, &sd.email, &sd.verified); err != nil {
						return fmt.Errorf("scan user row: %w", err)
					}
					seeds = append(seeds, sd)
				}
				if err := rows.Err(); err != nil {
					return fmt.Errorf("iterate users: %w", err)
				}

				for _, sd := range seeds {
					if _, err := exec.Exec(ctx,
						`INSERT INTO authsome_user_emails (id, user_id, app_id, env_id, email, verified, is_primary, source)
						 VALUES ($1, $2, $3, $4, LOWER($5), $6, TRUE, 'backfill')`,
						id.NewUserEmailID().String(), sd.userID, sd.appID, sd.envID, sd.email, sd.verified,
					); err != nil {
						return fmt.Errorf("backfill email for user %s: %w", sd.userID, err)
					}
				}
				return nil
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_user_emails;`)
				return err
			},
		},

		// Migration: email-verification OTP support.
		// Adds an attempts counter and replaces the UNIQUE token index with a
		// non-unique one (6-digit OTP codes are not globally unique across
		// users), plus a per-user lookup index for the active-code query.
		&migrate.Migration{
			Name:    "verification_otp_support",
			Version: "20260605000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_verifications
    ADD COLUMN IF NOT EXISTS attempts INTEGER NOT NULL DEFAULT 0;

DROP INDEX IF EXISTS idx_authsome_verifications_token;
CREATE INDEX IF NOT EXISTS idx_authsome_verifications_token
    ON authsome_verifications (token);
CREATE INDEX IF NOT EXISTS idx_authsome_verifications_active
    ON authsome_verifications (user_id, type, consumed, expires_at);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_verifications_active;
ALTER TABLE authsome_verifications DROP COLUMN IF EXISTS attempts;
`)
				return err
			},
		},

		// Migration 23: Recreate every app_id foreign key ON DELETE CASCADE.
		// Previously all 18 app_id FKs were NO ACTION, so DeleteApp failed with
		// a 23503 violation whenever the app had any children — and every app
		// gets a default environment at creation, so it failed in practice for
		// all apps. With CASCADE, a single DELETE on authsome_apps unwinds the
		// whole tree. Child-of-child FKs (e.g. sessions.user_id, orgs.created_by)
		// stay NO ACTION; their checks are deferred to statement end and pass
		// because those rows are removed by the same cascade. The constraint
		// names are PostgreSQL's deterministic defaults (<table>_app_id_fkey).
		&migrate.Migration{
			Name:    "cascade_app_id_foreign_keys",
			Version: "20260615000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				for _, t := range appIDForeignKeyTables {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %[1]s DROP CONSTRAINT IF EXISTS %[1]s_app_id_fkey;
ALTER TABLE %[1]s ADD CONSTRAINT %[1]s_app_id_fkey
    FOREIGN KEY (app_id) REFERENCES authsome_apps(id) ON DELETE CASCADE;`,
						t,
					)); err != nil {
						return fmt.Errorf("cascade app_id fk on %s: %w", t, err)
					}
				}
				for _, fk := range userIDForeignKeyCascades {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %[1]s DROP CONSTRAINT IF EXISTS %[1]s_%[2]s_fkey;
ALTER TABLE %[1]s ADD CONSTRAINT %[1]s_%[2]s_fkey
    FOREIGN KEY (%[2]s) REFERENCES authsome_users(id) ON DELETE CASCADE;`,
						fk.table, fk.column,
					)); err != nil {
						return fmt.Errorf("cascade %s.%s fk: %w", fk.table, fk.column, err)
					}
				}
				return nil
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				for _, fk := range userIDForeignKeyCascades {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %[1]s DROP CONSTRAINT IF EXISTS %[1]s_%[2]s_fkey;
ALTER TABLE %[1]s ADD CONSTRAINT %[1]s_%[2]s_fkey
    FOREIGN KEY (%[2]s) REFERENCES authsome_users(id);`,
						fk.table, fk.column,
					)); err != nil {
						return fmt.Errorf("revert %s.%s fk: %w", fk.table, fk.column, err)
					}
				}
				for _, t := range appIDForeignKeyTables {
					if _, err := exec.Exec(ctx, fmt.Sprintf(
						`ALTER TABLE %[1]s DROP CONSTRAINT IF EXISTS %[1]s_app_id_fkey;
ALTER TABLE %[1]s ADD CONSTRAINT %[1]s_app_id_fkey
    FOREIGN KEY (app_id) REFERENCES authsome_apps(id);`,
						t,
					)); err != nil {
						return fmt.Errorf("revert app_id fk on %s: %w", t, err)
					}
				}
				return nil
			},
		},

		// Migration: session roles. The role slugs a principal held when the
		// session was issued, stamped once rather than resolved per request
		// (see engine_session_roles.go). Stored as JSONB: a comma-separated
		// list would turn a slug containing a comma into two roles nobody
		// granted, and these strings are read back as an authorization
		// decision.
		//
		// NOT NULL with a default: fromSession always marshals, the way
		// fromApp does for metadata, so no NULL is ever written. A nullable
		// column would also have to survive a scan into json.RawMessage,
		// which cannot take a nil driver value.
		//
		// Existing rows backfill to '[]', which decodes to no roles, so a
		// session issued before this migration authorizes nothing it did not
		// already authorize.
		&migrate.Migration{
			Name:    "add_session_roles",
			Version: "20260620000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS roles JSONB NOT NULL DEFAULT '[]'::jsonb;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS roles;
`)
				return err
			},
		},
		&migrate.Migration{
			Name:    "add_session_scopes",
			Version: "20260824000060",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS scopes JSONB NOT NULL DEFAULT '[]'::jsonb;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS scopes;
`)
				return err
			},
		},

		// Migration: session principal identity. A session may be owned by a
		// user or by a service account (session.Session), and until these
		// columns existed the store silently dropped which one — a
		// service-account session came back looking like an ordinary user
		// session whose user_id happened to be empty.
		//
		// Three things change together, and none works without the others:
		//
		//  1. principal_kind / service_account_id are added, NOT NULL with an
		//     empty default, matching every other optional id column on this
		//     table. Existing rows backfill to '', which reads back as an
		//     unset PrincipalKind. That is deliberately not normalized to
		//     "user": empty already means user for legacy rows, and inventing
		//     the value on read would erase the difference between a row that
		//     predates the column and one deliberately stamped.
		//
		//  2. The user_id foreign key is dropped. A service-account session has
		//     no user, so the FK rejected the insert outright with SQLSTATE
		//     23503 — a user-less session was simply not persistable here. The
		//     FK's only live job was rejecting inserts naming a nonexistent
		//     user: DeleteUser is a soft delete (sets deleted_at), so it never
		//     fired on user removal and never protected against dangling refs.
		//
		//  3. A CHECK replaces it, enforcing the invariant that actually
		//     matters and that this bug violated: a session has exactly one
		//     principal, never zero and never both. That is a stronger guard on
		//     the thing being read for authorization than an insert-time
		//     existence check on user_id.
		//
		// The CHECK validates existing rows when added. None can fail: until
		// now user_id was NOT NULL REFERENCES authsome_users(id), so every
		// stored row names a real user, and service_account_id did not exist.
		&migrate.Migration{
			Name:    "add_session_principal_identity",
			Version: "20260620000002",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS principal_kind TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS service_account_id TEXT NOT NULL DEFAULT '';

ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_user_id_fkey;

ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;
ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_principal_check CHECK (
        (principal_kind = 'service_account'
             AND service_account_id <> '' AND user_id = '')
        OR (principal_kind IN ('', 'user')
             AND user_id <> '' AND service_account_id = '')
    );

CREATE INDEX IF NOT EXISTS idx_authsome_sessions_service_account_id
    ON authsome_sessions (service_account_id)
    WHERE service_account_id <> '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Restoring the FK would fail against any service-account
				// session written since this migration ran, so those rows are
				// removed first. They are unreadable without principal_kind
				// anyway, which is the bug this migration fixes.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_sessions_service_account_id;
ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;

DELETE FROM authsome_sessions WHERE user_id = '';

ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_user_id_fkey
    FOREIGN KEY (user_id) REFERENCES authsome_users(id);

ALTER TABLE authsome_sessions
    DROP COLUMN IF EXISTS service_account_id,
    DROP COLUMN IF EXISTS principal_kind;
`)
				return err
			},
		},

		&migrate.Migration{
			Name:    "add_session_agent_principal",
			Version: "20260824000110",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				// The principal CHECK added in 20260620000002 admits only a
				// service-account session (no user) or a user session (no
				// service account). An agent session is neither: it names an
				// agent AND the human who delegated to it, so every insert
				// would fail with SQLSTATE 23514 until this widens.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS agent_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS grant_id TEXT NOT NULL DEFAULT '';

ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;
ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_principal_check CHECK (
        (principal_kind = 'service_account'
             AND service_account_id <> '' AND user_id = '' AND agent_id = '')
        OR (principal_kind = 'agent'
             AND agent_id <> '' AND grant_id <> '' AND user_id <> '' AND service_account_id = '')
        OR (principal_kind IN ('', 'user')
             AND user_id <> '' AND service_account_id = '' AND agent_id = '')
    );

CREATE INDEX IF NOT EXISTS idx_authsome_sessions_grant_id
    ON authsome_sessions (grant_id)
    WHERE grant_id <> '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Agent sessions cannot satisfy the narrower constraint, so
				// they go before it is restored.
				_, err := exec.Exec(ctx, `
DELETE FROM authsome_sessions WHERE principal_kind = 'agent';
DROP INDEX IF EXISTS idx_authsome_sessions_grant_id;
ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;
ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_principal_check CHECK (
        (principal_kind = 'service_account'
             AND service_account_id <> '' AND user_id = '')
        OR (principal_kind IN ('', 'user')
             AND user_id <> '' AND service_account_id = '')
    );
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS agent_id;
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS grant_id;
`)
				return err
			},
		},

		// Migration: the non-human principal table. postgres never had one:
		// the store methods were stubs, so no rows exist to preserve and this
		// creates the current shape directly rather than in two steps.
		&migrate.Migration{
			Name:    "create_authsome_service_accounts",
			Version: "20260824000050",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_service_accounts (
    id            TEXT PRIMARY KEY,
    app_id        TEXT NOT NULL REFERENCES authsome_apps(id) ON DELETE CASCADE,
    env_id        TEXT NOT NULL DEFAULT '',
    org_id        TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'service_account',
    name          TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    scopes        JSONB,
    owner_user_id TEXT NOT NULL DEFAULT '',
    parent_id     TEXT NOT NULL DEFAULT '',
    expires_at    TIMESTAMPTZ,
    active        BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT authsome_service_accounts_kind_check
        CHECK (kind IN ('agent', 'workload', 'service_account'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_service_accounts_app_name
    ON authsome_service_accounts (app_id, name);
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_owner
    ON authsome_service_accounts (owner_user_id)
    WHERE owner_user_id <> '';
-- Ephemeral children are reaped by parent and by expiry, so both are indexed.
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_parent
    ON authsome_service_accounts (parent_id)
    WHERE parent_id <> '';
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_expires
    ON authsome_service_accounts (expires_at)
    WHERE expires_at IS NOT NULL;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_service_accounts`)
				return err
			},
		},

		// Migration: delegation grants. The partial unique index is what makes
		// revocation work: a revoked row keeps its identity for audit while
		// freeing the slot for a fresh grant between the same two principals.
		&migrate.Migration{
			Name:    "create_authsome_delegations",
			Version: "20260824000051",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_delegations (
    id              TEXT PRIMARY KEY,
    app_id          TEXT NOT NULL REFERENCES authsome_apps(id) ON DELETE CASCADE,
    org_id          TEXT NOT NULL DEFAULT '',
    actor_kind      TEXT NOT NULL,
    actor_id        TEXT NOT NULL,
    subject_kind    TEXT NOT NULL,
    subject_id      TEXT NOT NULL,
    grant_kind      TEXT NOT NULL,
    scopes          JSONB,
    granted_by_kind TEXT NOT NULL DEFAULT '',
    granted_by_id   TEXT NOT NULL DEFAULT '',
    expires_at      TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT authsome_delegations_grant_kind_check
        CHECK (grant_kind IN ('delegation', 'impersonation'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_delegations_live
    ON authsome_delegations (app_id, actor_kind, actor_id, subject_kind, subject_id, grant_kind)
    WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_authsome_delegations_subject
    ON authsome_delegations (app_id, subject_kind, subject_id);
CREATE INDEX IF NOT EXISTS idx_authsome_delegations_actor
    ON authsome_delegations (app_id, actor_kind, actor_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_delegations`)
				return err
			},
		},

		// Migration: the actor chain on sessions, and the widened principal
		// check.
		//
		// The existing check admits only '' , 'user' and 'service_account'. A
		// delegated session still carries 'user' with a real user_id, because
		// the subject is the human and the agent is in the chain, so the check
		// only widens for standalone agent and workload sessions.
		//
		// impersonated_by stays. It is backfilled into actors here and dropped
		// in a later change, once the backfill has proven itself.
		&migrate.Migration{
			Name:    "add_session_actor_chain",
			Version: "20260824000052",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS actors        JSONB,
    ADD COLUMN IF NOT EXISTS actor_grant   TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS delegation_id TEXT NOT NULL DEFAULT '';

UPDATE authsome_sessions
   SET actors = jsonb_build_array(jsonb_build_object('kind', 'user', 'id', impersonated_by)),
       actor_grant = 'impersonation'
 WHERE impersonated_by <> ''
   AND actors IS NULL;

ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;
ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_principal_check CHECK (
        (principal_kind IN ('service_account', 'agent', 'workload')
             AND service_account_id <> '' AND user_id = '')
        OR (principal_kind IN ('', 'user')
             AND user_id <> '' AND service_account_id = '')
    );

CREATE INDEX IF NOT EXISTS idx_authsome_sessions_delegation_id
    ON authsome_sessions (delegation_id)
    WHERE delegation_id <> '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Rows written for an agent or workload subject violate the
				// narrower check, so they go before it is restored. They are
				// unreachable under the old schema anyway.
				//
				// That DELETE does not cover every loss this Down causes. A
				// delegated session (principal_kind='user', a real user_id, with
				// actors/actor_grant/delegation_id describing the agent acting for
				// them) satisfies the narrower check fine and is left in place, but
				// the DROP COLUMN below still takes its actors, actor_grant and
				// delegation_id with it. That session comes back as an ordinary,
				// full-authority user session with no record an agent was ever
				// involved. Re-running Up does not recover it either: the backfill
				// only reconstructs a chain from impersonated_by, and a delegation
				// (as opposed to an impersonation) never set that column, so there
				// is nothing to backfill from. A column drop cannot preserve data
				// it is dropping; this is not something to fix here, only
				// something an operator running this Down needs to know before
				// they do it.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_sessions_delegation_id;
DELETE FROM authsome_sessions WHERE principal_kind IN ('agent', 'workload');

ALTER TABLE authsome_sessions
    DROP CONSTRAINT IF EXISTS authsome_sessions_principal_check;
ALTER TABLE authsome_sessions
    ADD CONSTRAINT authsome_sessions_principal_check CHECK (
        (principal_kind = 'service_account'
             AND service_account_id <> '' AND user_id = '')
        OR (principal_kind IN ('', 'user')
             AND user_id <> '' AND service_account_id = '')
    );

ALTER TABLE authsome_sessions
    DROP COLUMN IF EXISTS delegation_id,
    DROP COLUMN IF EXISTS actor_grant,
    DROP COLUMN IF EXISTS actors;
`)
				return err
			},
		},

		// Migration: stop a lapsed grant from blocking a fresh one.
		//
		// The live-grant unique index filtered on `revoked_at IS NULL` alone,
		// which ignores expiry. StopImpersonation is the only thing that ever
		// writes revoked_at, so an impersonation session that simply ran out
		// of time left an unrevoked, expired row behind forever, and every
		// later Impersonate for that same admin and target hit the index and
		// came back "already active and must be stopped first". An admin could
		// impersonate a given user exactly once, ever.
		//
		// Expiry cannot go in the index predicate. Postgres requires a partial
		// index WHERE clause to be immutable, and every way of naming the
		// current time (now(), clock_timestamp(), CURRENT_TIMESTAMP) is not.
		// So the predicate narrows to the rows whose liveness the database CAN
		// decide on its own: never-revoked AND never-expiring. Those are still
		// hard-refused at the storage layer.
		//
		// Grants that DO carry an expiry are checked in Go instead, in
		// CreateDelegation, against the same principal.Delegation.IsActive the
		// rest of the system uses. That check is a read followed by a write
		// rather than one atomic statement, so two concurrent Impersonate
		// calls for the same admin and target could both land. The outcome is
		// two live impersonation sessions where one was intended, which is a
		// tidiness loss and not an escalation: both sessions belong to an
		// admin who was already authorized for exactly this, and the audit
		// record names them both.
		&migrate.Migration{
			Name:    "delegation_live_index_excludes_expired",
			Version: "20260824000100",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_delegations_live;
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_delegations_live
    ON authsome_delegations (app_id, actor_kind, actor_id, subject_kind, subject_id, grant_kind)
    WHERE revoked_at IS NULL AND expires_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_authsome_delegations_lookup
    ON authsome_delegations (app_id, actor_kind, actor_id, subject_kind, subject_id, grant_kind);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_delegations_lookup;
DROP INDEX IF EXISTS idx_authsome_delegations_live;
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_delegations_live
    ON authsome_delegations (app_id, actor_kind, actor_id, subject_kind, subject_id, grant_kind)
    WHERE revoked_at IS NULL;
`)
				return err
			},
		},
		&migrate.Migration{
			Name:    "add_session_audience",
			Version: "20260824000080",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS audience JSONB NOT NULL DEFAULT '[]'::jsonb;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS audience;
`)
				return err
			},
		},

		// Migration: DPoP confirmation key (RFC 9449).
		//
		// TEXT NOT NULL DEFAULT '' so every existing row backfills to the
		// unbound state. An unbound session authorises exactly what it
		// authorised before this column existed, which is what keeps the
		// rollout free of a flag day.
		//
		// No index. Sessions are still looked up by token; nothing queries
		// by thumbprint.
		&migrate.Migration{
			Name:    "add_session_dpop_jkt",
			Version: "20260824000040",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions
    ADD COLUMN IF NOT EXISTS dpop_jkt TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS dpop_jkt;
`)
				return err
			},
		},

		// Migration: when an invitation was last sent, for the resend limit.
		//
		// Nullable. A row from before this column reads as sent at created_at,
		// so no backfill is needed and no existing invitation changes meaning.
		&migrate.Migration{
			Name:    "add_invitation_sent_at",
			Version: "20261111000010",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_invitations ADD COLUMN IF NOT EXISTS sent_at TIMESTAMPTZ;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_invitations DROP COLUMN IF EXISTS sent_at;
`)
				return err
			},
		},

		// Migration: when a session passed a second factor. Nullable, so a
		// session from before this column reads as never verified.
		&migrate.Migration{
			Name:    "add_session_mfa_verified_at",
			Version: "20261111000020",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN IF NOT EXISTS mfa_verified_at TIMESTAMPTZ;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN IF EXISTS mfa_verified_at;
`)
				return err
			},
		},

		// Migration: the canonical form of every email (user.CanonicalEmail),
		// so sign-up can refuse a +tag or Gmail-dot alias of an inbox that
		// already has an account. Not unique: an app may allow aliases, and
		// existing data may already hold some. Backfilled in Go because the
		// rule lives in user.CanonicalEmail, not in SQL.
		&migrate.Migration{
			Name:    "add_user_email_canonical",
			Version: "20261209000010",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `
ALTER TABLE authsome_user_emails ADD COLUMN IF NOT EXISTS canonical_email TEXT NOT NULL DEFAULT '';
`); err != nil {
					return fmt.Errorf("add canonical_email: %w", err)
				}
				if err := backfillCanonicalEmails(ctx, exec); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `
CREATE INDEX IF NOT EXISTS idx_authsome_user_emails_canonical
    ON authsome_user_emails (app_id, canonical_email) WHERE deleted_at IS NULL;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `DROP INDEX IF EXISTS idx_authsome_user_emails_canonical;`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_user_emails DROP COLUMN IF EXISTS canonical_email;`)
				return err
			},
		},
	)
}

// backfillCanonicalEmails stamps canonical_email on every row that has none.
// Rows are read first and updated after, so no cursor is open during writes.
// It only touches empty rows, so a re-run is a no-op.
func backfillCanonicalEmails(ctx context.Context, exec migrate.Executor) error {
	rows, err := exec.Query(ctx, `SELECT id, email FROM authsome_user_emails WHERE canonical_email = ''`)
	if err != nil {
		return fmt.Errorf("list emails for canonical backfill: %w", err)
	}
	type row struct{ id, email string }
	var todo []row
	for rows.Next() {
		var r row
		if scanErr := rows.Scan(&r.id, &r.email); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan email row: %w", scanErr)
		}
		todo = append(todo, r)
	}
	if iterErr := rows.Err(); iterErr != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate email rows: %w", iterErr)
	}
	_ = rows.Close()

	for _, r := range todo {
		if _, err := exec.Exec(ctx,
			`UPDATE authsome_user_emails SET canonical_email = $1 WHERE id = $2`,
			user.CanonicalEmail(r.email), r.id,
		); err != nil {
			return fmt.Errorf("backfill canonical email for %s: %w", r.id, err)
		}
	}
	return nil
}
