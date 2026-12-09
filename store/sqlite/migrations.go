package sqlite

import (
	"context"
	"fmt"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/user"

	"github.com/xraph/grove/migrate"
)

// Migrations is the grove migration group for the AuthSome store (SQLite).
var Migrations = migrate.NewGroup("authsome")

func init() {
	Migrations.MustRegister(
		// Migration 1: Initial schema (apps, users, sessions, verifications,
		// password_resets, organizations, members, invitations, teams, devices,
		// webhooks, notifications)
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
    is_platform INTEGER NOT NULL DEFAULT 0,
    metadata    TEXT DEFAULT '{}',
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_apps_slug
    ON authsome_apps (slug);

CREATE TABLE IF NOT EXISTS authsome_users (
    id               TEXT PRIMARY KEY,
    app_id           TEXT NOT NULL,
    email            TEXT NOT NULL,
    email_verified   INTEGER NOT NULL DEFAULT 0,
    name             TEXT NOT NULL DEFAULT '',
    image            TEXT NOT NULL DEFAULT '',
    username         TEXT NOT NULL DEFAULT '',
    display_username TEXT NOT NULL DEFAULT '',
    phone            TEXT NOT NULL DEFAULT '',
    phone_verified   INTEGER NOT NULL DEFAULT 0,
    password_hash    TEXT NOT NULL DEFAULT '',
    banned           INTEGER NOT NULL DEFAULT 0,
    ban_reason       TEXT NOT NULL DEFAULT '',
    ban_expires      TEXT,
    metadata         TEXT DEFAULT '{}',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now')),
    deleted_at       TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_users_email
    ON authsome_users (app_id, email);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_users_username
    ON authsome_users (app_id, username) WHERE username != '';
CREATE INDEX IF NOT EXISTS idx_authsome_users_app
    ON authsome_users (app_id, created_at);

CREATE TABLE IF NOT EXISTS authsome_sessions (
    id                        TEXT PRIMARY KEY,
    app_id                    TEXT NOT NULL,
    user_id                   TEXT NOT NULL,
    org_id                    TEXT NOT NULL DEFAULT '',
    token                     TEXT NOT NULL,
    refresh_token             TEXT NOT NULL,
    ip_address                TEXT NOT NULL DEFAULT '',
    user_agent                TEXT NOT NULL DEFAULT '',
    device_id                 TEXT NOT NULL DEFAULT '',
    expires_at                TEXT NOT NULL,
    refresh_token_expires_at  TEXT NOT NULL,
    created_at                TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at                TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sessions_token
    ON authsome_sessions (token);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sessions_refresh_token
    ON authsome_sessions (refresh_token);
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_user
    ON authsome_sessions (user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_expires
    ON authsome_sessions (expires_at);

CREATE TABLE IF NOT EXISTS authsome_verifications (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    token      TEXT NOT NULL,
    type       TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    consumed   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_verifications_token
    ON authsome_verifications (token);

CREATE TABLE IF NOT EXISTS authsome_password_resets (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    token      TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    consumed   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_password_resets_token
    ON authsome_password_resets (token);

CREATE TABLE IF NOT EXISTS authsome_organizations (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    name       TEXT NOT NULL,
    slug       TEXT NOT NULL,
    logo       TEXT NOT NULL DEFAULT '',
    metadata   TEXT DEFAULT '{}',
    created_by TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_organizations_slug
    ON authsome_organizations (app_id, slug);
CREATE INDEX IF NOT EXISTS idx_authsome_organizations_app
    ON authsome_organizations (app_id, created_at);

CREATE TABLE IF NOT EXISTS authsome_members (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    role       TEXT NOT NULL DEFAULT 'member',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_members_user_org
    ON authsome_members (user_id, org_id);
CREATE INDEX IF NOT EXISTS idx_authsome_members_org
    ON authsome_members (org_id);

CREATE TABLE IF NOT EXISTS authsome_invitations (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL,
    email      TEXT NOT NULL,
    role       TEXT NOT NULL DEFAULT 'member',
    inviter_id TEXT NOT NULL,
    status     TEXT NOT NULL DEFAULT 'pending',
    token      TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_invitations_token
    ON authsome_invitations (token);
CREATE INDEX IF NOT EXISTS idx_authsome_invitations_org
    ON authsome_invitations (org_id, status);

CREATE TABLE IF NOT EXISTS authsome_teams (
    id         TEXT PRIMARY KEY,
    org_id     TEXT NOT NULL,
    name       TEXT NOT NULL,
    slug       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_teams_slug
    ON authsome_teams (org_id, slug);
CREATE INDEX IF NOT EXISTS idx_authsome_teams_org
    ON authsome_teams (org_id);

CREATE TABLE IF NOT EXISTS authsome_devices (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL,
    app_id       TEXT NOT NULL,
    name         TEXT NOT NULL DEFAULT '',
    type         TEXT NOT NULL DEFAULT '',
    browser      TEXT NOT NULL DEFAULT '',
    os           TEXT NOT NULL DEFAULT '',
    ip_address   TEXT NOT NULL DEFAULT '',
    fingerprint  TEXT NOT NULL DEFAULT '',
    trusted      INTEGER NOT NULL DEFAULT 0,
    last_seen_at TEXT NOT NULL DEFAULT (datetime('now')),
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_authsome_devices_user
    ON authsome_devices (user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_devices_fingerprint
    ON authsome_devices (user_id, fingerprint);

CREATE TABLE IF NOT EXISTS authsome_webhooks (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    url        TEXT NOT NULL,
    events     TEXT NOT NULL DEFAULT '[]',
    secret     TEXT NOT NULL DEFAULT '',
    active     INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_authsome_webhooks_app
    ON authsome_webhooks (app_id, active);

CREATE TABLE IF NOT EXISTS authsome_notifications (
    id         TEXT PRIMARY KEY,
    app_id     TEXT NOT NULL,
    user_id    TEXT NOT NULL,
    type       TEXT NOT NULL,
    channel    TEXT NOT NULL,
    subject    TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL DEFAULT '',
    sent       INTEGER NOT NULL DEFAULT 0,
    sent_at    TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_authsome_notifications_user
    ON authsome_notifications (user_id, created_at);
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
    app_id       TEXT NOT NULL,
    user_id      TEXT NOT NULL,
    name         TEXT NOT NULL,
    key_hash     TEXT NOT NULL,
    key_prefix   TEXT NOT NULL,
    scopes       TEXT NOT NULL DEFAULT '',
    expires_at   TEXT,
    last_used_at TEXT,
    revoked      INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_app
    ON authsome_api_keys (app_id, created_at);
CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_user
    ON authsome_api_keys (app_id, user_id, created_at);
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
    user_id    TEXT NOT NULL,
    method     TEXT NOT NULL,
    secret     TEXT NOT NULL,
    verified   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_mfa_enrollments_user_method
    ON authsome_mfa_enrollments (user_id, method);
CREATE INDEX IF NOT EXISTS idx_authsome_mfa_enrollments_user
    ON authsome_mfa_enrollments (user_id);

CREATE TABLE IF NOT EXISTS authsome_passkey_credentials (
    id               TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    app_id           TEXT NOT NULL,
    credential_id    BLOB NOT NULL,
    public_key       BLOB NOT NULL,
    attestation_type TEXT NOT NULL DEFAULT 'none',
    transport        TEXT NOT NULL DEFAULT '',
    sign_count       INTEGER NOT NULL DEFAULT 0,
    aaguid           BLOB,
    display_name     TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_passkey_credentials_cred_id
    ON authsome_passkey_credentials (credential_id);
CREATE INDEX IF NOT EXISTS idx_authsome_passkey_credentials_user
    ON authsome_passkey_credentials (user_id);

CREATE TABLE IF NOT EXISTS authsome_oauth_connections (
    id               TEXT PRIMARY KEY,
    app_id           TEXT NOT NULL,
    user_id          TEXT NOT NULL,
    provider         TEXT NOT NULL,
    provider_user_id TEXT NOT NULL,
    email            TEXT NOT NULL DEFAULT '',
    access_token     TEXT NOT NULL DEFAULT '',
    refresh_token    TEXT NOT NULL DEFAULT '',
    expires_at       TEXT,
    metadata         TEXT DEFAULT '{}',
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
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
    user_id    TEXT NOT NULL,
    code_hash  TEXT NOT NULL,
    used       INTEGER NOT NULL DEFAULT 0,
    used_at    TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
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
    ADD COLUMN impersonated_by TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite does not support DROP COLUMN prior to 3.35.0;
				// this is a best-effort rollback.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN impersonated_by;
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
    app_id       TEXT NOT NULL,
    org_id       TEXT NOT NULL DEFAULT '',
    provider     TEXT NOT NULL,
    protocol     TEXT NOT NULL,
    domain       TEXT NOT NULL,
    metadata_url TEXT NOT NULL DEFAULT '',
    client_id    TEXT NOT NULL DEFAULT '',
    issuer       TEXT NOT NULL DEFAULT '',
    active       INTEGER NOT NULL DEFAULT 1,
    created_at   TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_sso_connections_domain
    ON authsome_sso_connections (app_id, domain);
CREATE INDEX IF NOT EXISTS idx_authsome_sso_connections_app
    ON authsome_sso_connections (app_id, created_at);
CREATE INDEX IF NOT EXISTS idx_authsome_sso_connections_provider
    ON authsome_sso_connections (app_id, provider);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_sso_connections`)
				return err
			},
		},

		// Migration 7: Environments table + env_id columns on all scoped tables.
		&migrate.Migration{
			Name:    "create_environments",
			Version: "20240101000007",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				// Step 1: Create environments table.
				if _, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_environments (
    id          TEXT PRIMARY KEY,
    app_id      TEXT NOT NULL,
    name        TEXT NOT NULL,
    slug        TEXT NOT NULL,
    type        TEXT NOT NULL,
    is_default  INTEGER NOT NULL DEFAULT 0,
    color       TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    settings    TEXT DEFAULT NULL,
    cloned_from TEXT NOT NULL DEFAULT '',
    metadata    TEXT DEFAULT '{}',
    created_at  TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_environments_slug
    ON authsome_environments (app_id, slug);
CREATE INDEX IF NOT EXISTS idx_authsome_environments_app
    ON authsome_environments (app_id, created_at);
`); err != nil {
					return fmt.Errorf("create environments table: %w", err)
				}

				// Step 2: Add env_id columns to all scoped tables.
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
						`ALTER TABLE %s ADD COLUMN env_id TEXT NOT NULL DEFAULT ''`, t,
					)); err != nil {
						return fmt.Errorf("add env_id to %s: %w", t, err)
					}
				}

				return nil
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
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
						`ALTER TABLE %s DROP COLUMN env_id`, t,
					))
				}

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
    app_id     TEXT NOT NULL,
    form_type  TEXT NOT NULL DEFAULT 'signup',
    fields     TEXT NOT NULL DEFAULT '[]',
    active     INTEGER NOT NULL DEFAULT 1,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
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
    created_at       TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at       TEXT NOT NULL DEFAULT (datetime('now'))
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

		// Migration 9: App session configs table.
		&migrate.Migration{
			Name:    "create_app_session_configs",
			Version: "20240101000009",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_app_session_configs (
    id                       TEXT PRIMARY KEY,
    app_id                   TEXT NOT NULL,
    token_ttl_seconds        INTEGER,
    refresh_token_ttl_seconds INTEGER,
    max_active_sessions      INTEGER,
    rotate_refresh_token     INTEGER,
    bind_to_ip               INTEGER,
    bind_to_device           INTEGER,
    token_format             TEXT NOT NULL DEFAULT '',
    created_at               TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at               TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_app_session_configs_app
    ON authsome_app_session_configs (app_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_app_session_configs`)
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
ALTER TABLE authsome_users ADD COLUMN last_name TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_users DROP COLUMN last_name;
ALTER TABLE authsome_users RENAME COLUMN first_name TO name;
`)
				return err
			},
		},
		// Migration 11: Add public key columns to API keys table.
		&migrate.Migration{
			Name:    "add_api_key_public_key",
			Version: "20240101000011",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_api_keys ADD COLUMN public_key TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_api_keys ADD COLUMN public_key_prefix TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_authsome_api_keys_public_key ON authsome_api_keys (app_id, public_key);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_api_keys_public_key;
ALTER TABLE authsome_api_keys DROP COLUMN public_key_prefix;
ALTER TABLE authsome_api_keys DROP COLUMN public_key;
`)
				return err
			},
		},

		// Migration 12: Add publishable_key column to apps table.
		&migrate.Migration{
			Name:    "add_app_publishable_key",
			Version: "20240101000012",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_apps ADD COLUMN publishable_key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_apps_publishable_key
    ON authsome_apps (publishable_key) WHERE publishable_key != '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_apps_publishable_key;
ALTER TABLE authsome_apps DROP COLUMN publishable_key;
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
ALTER TABLE authsome_sessions ADD COLUMN last_activity_at DATETIME;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN last_activity_at;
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
    value       TEXT DEFAULT '{}',
    scope       TEXT NOT NULL DEFAULT 'global',
    scope_id    TEXT NOT NULL DEFAULT '',
    app_id      TEXT NOT NULL DEFAULT '',
    org_id      TEXT NOT NULL DEFAULT '',
    enforced    INTEGER NOT NULL DEFAULT 0,
    namespace   TEXT NOT NULL DEFAULT '',
    version     INTEGER NOT NULL DEFAULT 1,
    updated_by  TEXT NOT NULL DEFAULT '',
    created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_settings_key_scope
    ON authsome_settings (key, scope, scope_id);
CREATE INDEX IF NOT EXISTS idx_authsome_settings_namespace
    ON authsome_settings (namespace);

CREATE TABLE IF NOT EXISTS authsome_app_client_configs (
    id                  TEXT PRIMARY KEY,
    app_id              TEXT NOT NULL UNIQUE,
    password_enabled    INTEGER,
    passkey_enabled     INTEGER,
    magic_link_enabled  INTEGER,
    mfa_enabled         INTEGER,
    sso_enabled         INTEGER,
    social_enabled      INTEGER,
    social_providers    TEXT DEFAULT '[]',
    mfa_methods         TEXT DEFAULT '[]',
    app_name            TEXT,
    logo_url            TEXT,
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at          DATETIME NOT NULL DEFAULT (datetime('now'))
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
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN waitlist_enabled INTEGER;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN waitlist_enabled;`)
				return err
			},
		},

		// Migration 16: Add require_email_verification column to app_client_configs.
		&migrate.Migration{
			Name:    "add_require_email_verification_to_client_config",
			Version: "20260324000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN require_email_verification INTEGER;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN require_email_verification;`)
				return err
			},
		},
		// Migration 17: Add signup_enabled column to app_client_configs.
		&migrate.Migration{
			Name:    "add_signup_enabled_to_client_config",
			Version: "20260330000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN signup_enabled INTEGER;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN signup_enabled;`)
				return err
			},
		},
		// Migration 18: Add mfa_required column to app_client_configs.
		&migrate.Migration{
			Name:    "add_mfa_required_to_client_config",
			Version: "20260502000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs ADD COLUMN mfa_required INTEGER;`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_app_client_configs DROP COLUMN mfa_required;`)
				return err
			},
		},
		// Migration 19: Add family_id column to sessions for refresh-token
		// replay detection.
		&migrate.Migration{
			Name:    "add_session_family_id",
			Version: "20260502000002",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `ALTER TABLE authsome_sessions ADD COLUMN family_id TEXT NOT NULL DEFAULT '';`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `CREATE INDEX IF NOT EXISTS idx_authsome_sessions_family_id ON authsome_sessions (family_id);`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `DROP INDEX IF EXISTS idx_authsome_sessions_family_id;`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_sessions DROP COLUMN family_id;`)
				return err
			},
		},
		// Migration 20: Create authsome_revoked_refresh_tokens table.
		&migrate.Migration{
			Name:    "create_revoked_refresh_tokens",
			Version: "20260502000003",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_revoked_refresh_tokens (
    token_hash TEXT PRIMARY KEY,
    family_id  TEXT NOT NULL,
    revoked_at TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT ''
);`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `CREATE INDEX IF NOT EXISTS idx_authsome_revoked_refresh_tokens_family_id ON authsome_revoked_refresh_tokens (family_id);`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_revoked_refresh_tokens;`)
				return err
			},
		},
		// Migration 21: Fix the username unique index to skip empty
		// values. The migration 1 definition omitted the WHERE clause
		// that postgres has, so two users without a username collide
		// on idx_authsome_users_username with a generic UNIQUE
		// constraint failure (now mapped to ErrUsernameTaken via
		// sqliteError, but the deeper fix is to stop the index from
		// indexing empty strings at all). SQLite has supported partial
		// unique indexes since 3.8.
		&migrate.Migration{
			Name:    "fix_username_index_skip_empty",
			Version: "20260502000005",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `DROP INDEX IF EXISTS idx_authsome_users_username;`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `CREATE UNIQUE INDEX idx_authsome_users_username ON authsome_users (app_id, username) WHERE username != '';`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				if _, err := exec.Exec(ctx, `DROP INDEX IF EXISTS idx_authsome_users_username;`); err != nil {
					return err
				}
				_, err := exec.Exec(ctx, `CREATE UNIQUE INDEX idx_authsome_users_username ON authsome_users (app_id, username);`)
				return err
			},
		},
		// Migration 22: User emails table (multiple emails per account).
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
    user_id    TEXT NOT NULL,
    app_id     TEXT NOT NULL,
    env_id     TEXT NOT NULL,
    email      TEXT NOT NULL,
    verified   INTEGER NOT NULL DEFAULT 0,
    is_primary INTEGER NOT NULL DEFAULT 0,
    source     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL DEFAULT (datetime('now')),
    updated_at TIMESTAMP NOT NULL DEFAULT (datetime('now')),
    deleted_at TIMESTAMP
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_user_emails_unique
    ON authsome_user_emails (app_id, env_id, email) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_user_emails_primary
    ON authsome_user_emails (user_id) WHERE is_primary = 1 AND deleted_at IS NULL;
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
					verified                    int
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
						 VALUES (?, ?, ?, ?, LOWER(?), ?, 1, 'backfill')`,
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

		// Migration: email-verification OTP support (attempts counter +
		// non-unique token index, since 6-digit OTP codes are not globally
		// unique across users).
		&migrate.Migration{
			Name:    "verification_otp_support",
			Version: "20260605000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_verifications ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
DROP INDEX IF EXISTS idx_authsome_verifications_token;
CREATE INDEX IF NOT EXISTS idx_authsome_verifications_token
    ON authsome_verifications (token);
CREATE INDEX IF NOT EXISTS idx_authsome_verifications_active
    ON authsome_verifications (user_id, type, consumed, expires_at);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP INDEX IF EXISTS idx_authsome_verifications_active;`)
				return err
			},
		},

		// Migration: session roles. The role slugs a principal held when the
		// session was issued, stamped once rather than resolved per request
		// (see engine_session_roles.go). Stored as a JSON array in a text
		// column: a comma-separated list would turn a slug containing a comma
		// into two roles nobody granted, and these strings are read back as
		// an authorization decision.
		//
		// NOT NULL with a default, like add_session_impersonation, because
		// nothing in this file ever writes SQL NULL into a JSON column:
		// fromSession always marshals, exactly as fromApp does for metadata.
		// A nullable column would be scanned into json.RawMessage, which
		// cannot take a nil driver value, and every pre-existing row would
		// fail to read.
		//
		// Existing rows backfill to '', which decodes to no roles, so a
		// session issued before this migration authorizes nothing it did not
		// already authorize. Those sessions carry no roles until they are
		// replaced, which is the same staleness the stamping design accepts
		// everywhere else.
		&migrate.Migration{
			Name:    "add_session_roles",
			Version: "20260620000001",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN roles TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite gained DROP COLUMN in 3.35.0; older engines fail
				// here, which matches how add_session_impersonation rolls back.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN roles;
`)
				return err
			},
		},
		&migrate.Migration{
			Name:    "add_session_scopes",
			Version: "20260824000060",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN scopes TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite gained DROP COLUMN in 3.35.0; older engines fail here,
				// matching how add_session_roles rolls back.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN scopes;
`)
				return err
			},
		},

		// Migration: session principal identity. A session may be owned by a
		// user or by a service account (session.Session), and until these
		// columns existed the store silently dropped which one. A
		// service-account session persisted and read back came out with no
		// principal at all — and because toSession parsed user_id unguarded,
		// the read failed outright with `id: parse "": empty string`.
		//
		// NOT NULL with an empty default, matching every other optional id
		// column on this table (org_id, device_id, family_id,
		// impersonated_by): empty is the absent marker, and toSession guards
		// each one before parsing.
		//
		// Existing rows backfill to '', which reads back as an unset
		// PrincipalKind. That is deliberately not normalized to "user" —
		// empty already means user for legacy rows, and inventing the value on
		// read would erase the difference between a row that predates the
		// column and one deliberately stamped.
		//
		// Unlike postgres this carries no CHECK enforcing the
		// user-xor-service-account invariant. SQLite cannot add a constraint
		// to an existing table, so it would need the full table rebuild in
		// migrations_timestamps.go, whose CREATE TABLE would have to hardcode
		// every column added to date — coupling this migration to
		// add_session_roles having already run. The invariant is enforced in
		// postgres and in the store layer; see the note in the review summary.
		&migrate.Migration{
			Name:    "add_session_principal_identity",
			Version: "20260620000002",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN principal_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_sessions ADD COLUMN service_account_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_service_account_id
    ON authsome_sessions (service_account_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite gained DROP COLUMN in 3.35.0; older engines fail
				// here, which matches how add_session_impersonation rolls back.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_sessions_service_account_id;
ALTER TABLE authsome_sessions DROP COLUMN service_account_id;
ALTER TABLE authsome_sessions DROP COLUMN principal_kind;
`)
				return err
			},
		},

		&migrate.Migration{
			Name:    "add_session_agent_principal",
			Version: "20260824000110",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_sessions ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_authsome_sessions_grant_id
    ON authsome_sessions (grant_id);
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Agent rows carry no CHECK on sqlite to violate, so dropping
				// the columns without removing them first would silently
				// orphan authenticating agent sessions: rows left with
				// principal_kind='agent' and no agent_id/grant_id, still
				// matched by token lookup and permanently unreachable by
				// grant revocation. Delete them first, matching the postgres
				// Down above.
				_, err := exec.Exec(ctx, `
DELETE FROM authsome_sessions WHERE principal_kind = 'agent';
DROP INDEX IF EXISTS idx_authsome_sessions_grant_id;
ALTER TABLE authsome_sessions DROP COLUMN agent_id;
ALTER TABLE authsome_sessions DROP COLUMN grant_id;
`)
				return err
			},
		},

		// Migration: service accounts, the sqlite twin of the postgres
		// authsome_service_accounts table. Timestamp columns are declared
		// TIMESTAMP rather than TEXT: modernc.org/sqlite only converts a
		// column back into time.Time on Scan when its declared type
		// (lowercased) is one of date/datetime/time/timestamp, exactly the
		// quirk documented at the top of migrations_timestamps.go. This is a
		// brand-new table, so it is declared correctly from the start rather
		// than needing that file's rebuild treatment later.
		//
		// scopes is TEXT holding a JSON array, matching how every other
		// scopes/roles column on this backend stores JSON in a TEXT column;
		// sqlite has no native JSONB type to lean on the way postgres does.
		&migrate.Migration{
			Name:    "create_authsome_service_accounts",
			Version: "20260824000050",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_service_accounts (
    id            TEXT PRIMARY KEY,
    app_id        TEXT NOT NULL,
    env_id        TEXT NOT NULL DEFAULT '',
    org_id        TEXT NOT NULL DEFAULT '',
    kind          TEXT NOT NULL DEFAULT 'service_account',
    name          TEXT NOT NULL,
    description   TEXT NOT NULL DEFAULT '',
    scopes        TEXT NOT NULL DEFAULT '',
    owner_user_id TEXT NOT NULL DEFAULT '',
    parent_id     TEXT NOT NULL DEFAULT '',
    expires_at    TIMESTAMP,
    active        INTEGER NOT NULL DEFAULT 1,
    created_at    TIMESTAMP NOT NULL DEFAULT (datetime('now')),
    updated_at    TIMESTAMP NOT NULL DEFAULT (datetime('now')),
    CHECK (kind IN ('agent', 'workload', 'service_account'))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_authsome_service_accounts_app_name
    ON authsome_service_accounts (app_id, name);
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_owner
    ON authsome_service_accounts (owner_user_id) WHERE owner_user_id <> '';
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_parent
    ON authsome_service_accounts (parent_id) WHERE parent_id <> '';
CREATE INDEX IF NOT EXISTS idx_authsome_service_accounts_expires
    ON authsome_service_accounts (expires_at) WHERE expires_at IS NOT NULL;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_service_accounts;`)
				return err
			},
		},

		// Migration: delegation grants, the sqlite twin of authsome_delegations
		// in postgres. The partial unique index on live rows is what lets a
		// revoked grant free its (app, actor, subject, kind) slot for a fresh
		// one while keeping the revoked row around for audit.
		&migrate.Migration{
			Name:    "create_authsome_delegations",
			Version: "20260824000051",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
CREATE TABLE IF NOT EXISTS authsome_delegations (
    id              TEXT PRIMARY KEY,
    app_id          TEXT NOT NULL,
    org_id          TEXT NOT NULL DEFAULT '',
    actor_kind      TEXT NOT NULL,
    actor_id        TEXT NOT NULL,
    subject_kind    TEXT NOT NULL,
    subject_id      TEXT NOT NULL,
    grant_kind      TEXT NOT NULL,
    scopes          TEXT NOT NULL DEFAULT '',
    granted_by_kind TEXT NOT NULL DEFAULT '',
    granted_by_id   TEXT NOT NULL DEFAULT '',
    expires_at      TIMESTAMP,
    revoked_at      TIMESTAMP,
    created_at      TIMESTAMP NOT NULL DEFAULT (datetime('now')),
    updated_at      TIMESTAMP NOT NULL DEFAULT (datetime('now')),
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
				_, err := exec.Exec(ctx, `DROP TABLE IF EXISTS authsome_delegations;`)
				return err
			},
		},

		// Migration: the actor chain on sessions, sqlite's counterpart to
		// postgres's add_session_actor_chain. authsome_sessions carries no
		// principal CHECK constraint on this backend (confirmed against the
		// bare ADD COLUMN in add_session_principal_identity above), so unlike
		// postgres this migration needs no table rebuild: three columns, the
		// backfill, and one index.
		//
		// impersonated_by stays. It is backfilled into actors here, matching
		// how postgres does it, except sqlite has no jsonb_build_array so the
		// single-element chain is written by string concatenation instead.
		&migrate.Migration{
			Name:    "add_session_actor_chain",
			Version: "20260824000052",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN actors TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_sessions ADD COLUMN actor_grant TEXT NOT NULL DEFAULT '';
ALTER TABLE authsome_sessions ADD COLUMN delegation_id TEXT NOT NULL DEFAULT '';

UPDATE authsome_sessions
   SET actors = '[{"kind":"user","id":"' || impersonated_by || '"}]',
       actor_grant = 'impersonation'
 WHERE impersonated_by <> '' AND actors = '';

CREATE INDEX IF NOT EXISTS idx_authsome_sessions_delegation_id
    ON authsome_sessions (delegation_id) WHERE delegation_id <> '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite gained DROP COLUMN in 3.35.0; older engines fail
				// here, matching how the other session ALTERs in this file
				// roll back.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_sessions_delegation_id;
ALTER TABLE authsome_sessions DROP COLUMN delegation_id;
ALTER TABLE authsome_sessions DROP COLUMN actor_grant;
ALTER TABLE authsome_sessions DROP COLUMN actors;
`)
				return err
			},
		},

		// Migration: stop a lapsed grant from blocking a fresh one. Sqlite's
		// counterpart to postgres's delegation_live_index_excludes_expired,
		// and the reasoning is identical, down to the same constraint on the
		// predicate: sqlite requires a partial index WHERE clause to be
		// deterministic, so datetime('now') is no more usable here than
		// clock_timestamp() is there.
		//
		// The predicate therefore covers only what the database can decide by
		// itself, never-revoked AND never-expiring, and CreateDelegation
		// carries the liveness check for grants that do expire. See the
		// postgres migration for the concurrency trade that leaves.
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

		// Migration 23: Finish what migration 7 started. That migration
		// created the environments table and added env_id columns defaulted
		// to '', but it never ported the rest of the postgres version: no
		// default environment was created per app, no env_id was backfilled,
		// and the users unique indexes stayed on (app_id, email) and
		// (app_id, username). The result was a backend that disagreed with
		// postgres about whether two environments of one app may hold the
		// same address, and rows that belonged to no environment at all.
		&migrate.Migration{
			Name:    "env_scope_user_unique_indexes",
			Version: "20260824000090",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				if err := backfillDefaultEnvironments(ctx, exec); err != nil {
					return err
				}
				// Rebuild the users unique indexes with env_id, matching the
				// postgres definitions including their deleted_at clause so a
				// soft-deleted user frees its address on every backend.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_users_email;
CREATE UNIQUE INDEX idx_authsome_users_email
    ON authsome_users (app_id, env_id, email) WHERE deleted_at IS NULL;

DROP INDEX IF EXISTS idx_authsome_users_username;
CREATE UNIQUE INDEX idx_authsome_users_username
    ON authsome_users (app_id, env_id, username) WHERE deleted_at IS NULL AND username != '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// Only the indexes roll back. The backfilled env_id values and
				// the default environments are left in place: dropping them
				// would strand rows that later migrations and the running code
				// both now depend on.
				_, err := exec.Exec(ctx, `
DROP INDEX IF EXISTS idx_authsome_users_email;
CREATE UNIQUE INDEX idx_authsome_users_email
    ON authsome_users (app_id, email);

DROP INDEX IF EXISTS idx_authsome_users_username;
CREATE UNIQUE INDEX idx_authsome_users_username
    ON authsome_users (app_id, username) WHERE username != '';
`)
				return err
			},
		},
		&migrate.Migration{
			Name:    "add_session_audience",
			Version: "20260824000080",
			Up: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions ADD COLUMN audience TEXT NOT NULL DEFAULT '[]';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN audience;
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
ALTER TABLE authsome_sessions ADD COLUMN dpop_jkt TEXT NOT NULL DEFAULT '';
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite does not support DROP COLUMN prior to 3.35.0;
				// this is a best-effort rollback.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN dpop_jkt;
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
ALTER TABLE authsome_invitations ADD COLUMN sent_at TIMESTAMP;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				// SQLite does not support DROP COLUMN prior to 3.35.0;
				// this is a best-effort rollback.
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_invitations DROP COLUMN sent_at;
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
ALTER TABLE authsome_sessions ADD COLUMN mfa_verified_at TIMESTAMP;
`)
				return err
			},
			Down: func(ctx context.Context, exec migrate.Executor) error {
				_, err := exec.Exec(ctx, `
ALTER TABLE authsome_sessions DROP COLUMN mfa_verified_at;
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
ALTER TABLE authsome_user_emails ADD COLUMN canonical_email TEXT NOT NULL DEFAULT '';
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
				_, err := exec.Exec(ctx, `ALTER TABLE authsome_user_emails DROP COLUMN canonical_email;`)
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
			`UPDATE authsome_user_emails SET canonical_email = ? WHERE id = ?`,
			user.CanonicalEmail(r.email), r.id,
		); err != nil {
			return fmt.Errorf("backfill canonical email for %s: %w", r.id, err)
		}
	}
	return nil
}

// backfillDefaultEnvironments gives every app a default environment if it has
// none, then stamps every scoped row still carrying the empty env_id that
// migration 7 defaulted them to.
//
// Both halves are idempotent: an app that already has a default environment
// keeps it, and a row whose env_id is already set is left alone. Apps with no
// default environment (which cannot happen after the first half, but is
// guarded anyway) leave their rows untouched rather than writing a NULL into
// a NOT NULL column.
func backfillDefaultEnvironments(ctx context.Context, exec migrate.Executor) error {
	rows, err := exec.Query(ctx, `
SELECT a.id FROM authsome_apps a
WHERE NOT EXISTS (
    SELECT 1 FROM authsome_environments e
    WHERE e.app_id = a.id AND e.is_default = TRUE
)`)
	if err != nil {
		return fmt.Errorf("list apps without a default environment: %w", err)
	}
	var appIDs []string
	for rows.Next() {
		var aID string
		if scanErr := rows.Scan(&aID); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan app row: %w", scanErr)
		}
		appIDs = append(appIDs, aID)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate apps: %w", rowsErr)
	}
	_ = rows.Close()

	for _, aID := range appIDs {
		if _, err := exec.Exec(ctx,
			`INSERT INTO authsome_environments (id, app_id, name, slug, type, is_default, color)
			 VALUES (?, ?, 'Production', 'production', 'production', TRUE, '#ef4444')`,
			id.NewEnvironmentID().String(), aID,
		); err != nil {
			return fmt.Errorf("create default env for app %s: %w", aID, err)
		}
	}

	for _, t := range envScopedTables {
		if _, err := exec.Exec(ctx, fmt.Sprintf(`
UPDATE %s SET env_id = (
    SELECT e.id FROM authsome_environments e
    WHERE e.app_id = %s.app_id AND e.is_default = TRUE
)
WHERE (env_id IS NULL OR env_id = '')
  AND EXISTS (
    SELECT 1 FROM authsome_environments e
    WHERE e.app_id = %s.app_id AND e.is_default = TRUE
)`, t, t, t)); err != nil {
			return fmt.Errorf("backfill env_id for %s: %w", t, err)
		}
	}
	return nil
}

// envScopedTables are the tables migration 7 gave an env_id column. They are
// listed here rather than reused from that migration so a later change to one
// list cannot silently alter the other.
var envScopedTables = []string{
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
