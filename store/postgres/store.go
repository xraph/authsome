// Package postgres implements the AuthSome store interface using grove ORM (PostgreSQL).
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xraph/grove"
	"github.com/xraph/grove/drivers/pgdriver"
	"github.com/xraph/grove/migrate"

	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/appclientconfig"
	"github.com/xraph/authsome/appsessionconfig"
	"github.com/xraph/authsome/device"
	"github.com/xraph/authsome/environment"
	"github.com/xraph/authsome/formconfig"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/notification"
	"github.com/xraph/authsome/organization"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/user"
	"github.com/xraph/authsome/webhook"
)

// Store implements store.Store using grove ORM (PostgreSQL).
type Store struct {
	db *grove.DB
	pg *pgdriver.PgDB
}

// Compile-time interface checks.
var (
	_ store.Store      = (*Store)(nil)
	_ user.BatchGetter = (*Store)(nil)
)

// New creates a new PostgreSQL-backed store.
func New(db *grove.DB) *Store {
	return &Store{
		db: db,
		pg: pgdriver.Unwrap(db),
	}
}

// DB returns the underlying grove.DB for advanced use cases.
func (s *Store) DB() *grove.DB { return s.db }

// ──────────────────────────────────────────────────
// Lifecycle
// ──────────────────────────────────────────────────

// Migrate runs all registered migrations via the grove orchestrator.
func (s *Store) Migrate(ctx context.Context, extraGroups ...*migrate.Group) error {
	executor, err := migrate.NewExecutorFor(s.pg)
	if err != nil {
		return fmt.Errorf("authsome/postgres: create migration executor: %w", err)
	}

	groups := make([]*migrate.Group, 0, 1+len(extraGroups))
	groups = append(groups, Migrations)
	groups = append(groups, extraGroups...)

	orch := migrate.NewOrchestrator(executor, groups...)
	if _, err := orch.Migrate(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: migration failed: %w", err)
	}

	return nil
}

// Ping checks database connectivity.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.Ping(ctx)
}

// Close closes the database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// ──────────────────────────────────────────────────
// App store
// ──────────────────────────────────────────────────

func (s *Store) CreateApp(ctx context.Context, a *app.App) error {
	m := fromApp(a)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetApp(ctx context.Context, appID id.AppID) (*app.App, error) {
	m := new(AppModel)
	err := s.pg.NewSelect(m).Where("id = ?", appID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toApp(m)
}

func (s *Store) GetAppBySlug(ctx context.Context, slug string) (*app.App, error) {
	m := new(AppModel)
	err := s.pg.NewSelect(m).Where("slug = ?", slug).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toApp(m)
}

func (s *Store) GetAppByPublishableKey(ctx context.Context, key string) (*app.App, error) {
	m := new(AppModel)
	err := s.pg.NewSelect(m).Where("publishable_key = ?", key).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toApp(m)
}

func (s *Store) GetPlatformApp(ctx context.Context) (*app.App, error) {
	m := new(AppModel)
	err := s.pg.NewSelect(m).Where("is_platform = ?", true).Limit(1).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toApp(m)
}

func (s *Store) UpdateApp(ctx context.Context, a *app.App) error {
	now := time.Now()
	m := fromApp(a)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	a.UpdatedAt = now
	return nil
}

// DeleteApp removes the app and all of its data. Deleting the app row cascades
// (ON DELETE CASCADE, see the "cascade_app_id_foreign_keys" migration) to every
// table whose app_id references authsome_apps(id): users, sessions,
// environments, organizations, webhooks, oauth2 clients, ... The few app-scoped
// config tables (branding, session/client configs, settings) carry an app_id
// column but no foreign key, so they are deleted explicitly. Everything runs in
// one transaction so the app is never left half-deleted. Global settings (empty
// app_id) are left untouched.
func (s *Store) DeleteApp(ctx context.Context, appID id.AppID) error {
	ptx, err := s.pg.BeginTxQuery(ctx, nil)
	if err != nil {
		return fmt.Errorf("authsome/postgres: begin tx for app cascade: %w", err)
	}
	defer func() { _ = ptx.Rollback() }() //nolint:errcheck // best-effort rollback after commit

	aid := appID.String()

	for _, m := range []any{
		&BrandingConfigModel{},
		&AppSessionConfigModel{},
		&AppClientConfigModel{},
		&SettingModel{},
	} {
		if _, err := ptx.NewDelete(m).Where("app_id = ?", aid).Exec(ctx); err != nil {
			return fmt.Errorf("authsome/postgres: delete app config: %w", pgError(err))
		}
	}

	if _, err := ptx.NewDelete(&AppModel{}).Where("id = ?", aid).Exec(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: delete app row: %w", pgError(err))
	}

	if err := ptx.Commit(); err != nil {
		return fmt.Errorf("authsome/postgres: commit app cascade: %w", err)
	}
	return nil
}

func (s *Store) ListApps(ctx context.Context) ([]*app.App, error) {
	var models []AppModel
	err := s.pg.NewSelect(&models).OrderExpr("created_at DESC").Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*app.App, 0, len(models))
	for i := range models {
		a, err := toApp(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// User store
// ──────────────────────────────────────────────────

func (s *Store) CreateUser(ctx context.Context, u *user.User) error {
	m := fromUser(u)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetUser(ctx context.Context, userID id.UserID) (*user.User, error) {
	m := new(UserModel)
	err := s.pg.NewSelect(m).Where("id = ?", userID.String()).Where("deleted_at IS NULL").Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toUser(m)
}

// GetUsers reads the live users with the given IDs in one query. IDs with no
// live user are left out. See user.BatchGetter.
func (s *Store) GetUsers(ctx context.Context, userIDs []id.UserID) ([]*user.User, error) {
	keys := uniqueUserIDs(userIDs)
	if len(keys) == 0 {
		return []*user.User{}, nil
	}
	args := make([]any, len(keys))
	for i, k := range keys {
		args[i] = k
	}
	var models []UserModel
	err := s.pg.NewSelect(&models).
		Where("id IN (?"+strings.Repeat(", ?", len(keys)-1)+")", args...).
		Where("deleted_at IS NULL").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	users := make([]*user.User, 0, len(models))
	for i := range models {
		u, err := toUser(&models[i])
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, nil
}

// uniqueUserIDs returns the string form of each distinct ID, in first-seen
// order.
func uniqueUserIDs(userIDs []id.UserID) []string {
	seen := make(map[string]struct{}, len(userIDs))
	keys := make([]string, 0, len(userIDs))
	for _, uid := range userIDs {
		k := uid.String()
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	return keys
}

func (s *Store) GetUserByEmail(ctx context.Context, appID id.AppID, envID id.EnvironmentID, email string) (*user.User, error) {
	m := new(UserModel)
	q := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("email = ?", email).
		Where("deleted_at IS NULL")
	if !envID.IsNil() {
		q = q.Where("env_id = ?", envID.String())
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	return toUser(m)
}

func (s *Store) GetUserByPhone(ctx context.Context, appID id.AppID, envID id.EnvironmentID, phone string) (*user.User, error) {
	m := new(UserModel)
	q := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("phone = ?", phone).
		Where("deleted_at IS NULL")
	if !envID.IsNil() {
		q = q.Where("env_id = ?", envID.String())
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	return toUser(m)
}

func (s *Store) GetUserByUsername(ctx context.Context, appID id.AppID, envID id.EnvironmentID, username string) (*user.User, error) {
	m := new(UserModel)
	q := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("username = ?", username).
		Where("deleted_at IS NULL")
	if !envID.IsNil() {
		q = q.Where("env_id = ?", envID.String())
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	return toUser(m)
}

func (s *Store) UpdateUser(ctx context.Context, u *user.User) error {
	now := time.Now()
	m := fromUser(u)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	u.UpdatedAt = now
	return nil
}

func (s *Store) DeleteUser(ctx context.Context, userID id.UserID) error {
	now := time.Now()
	_, err := s.pg.NewUpdate((*UserModel)(nil)).
		Set("deleted_at = ?", now).
		Where("id = ?", userID.String()).
		Where("deleted_at IS NULL").
		Exec(ctx)
	return pgError(err)
}

func (s *Store) ListUsers(ctx context.Context, q *user.Query) (*user.List, error) {
	var models []UserModel
	query := s.pg.NewSelect(&models).
		Where("app_id = ?", q.AppID.String()).
		Where("deleted_at IS NULL")

	if !q.EnvID.IsNil() {
		query = query.Where("env_id = ?", q.EnvID.String())
	}

	if q.Email != "" {
		query = query.Where("email ILIKE ?", "%"+q.Email+"%")
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}

	if q.Cursor != "" {
		query = query.Where("id < ?", q.Cursor)
	}

	query = query.OrderExpr("id DESC").Limit(limit + 1)

	err := query.Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}

	list := &user.List{
		Users: make([]*user.User, 0, len(models)),
		Total: len(models),
	}

	// Adjust total if we fetched the extra sentinel row (limit+1).
	if len(models) > limit {
		list.Total = limit // at least `limit` results; exact total unknown
	}

	for i := range models {
		if i >= limit {
			list.NextCursor = models[i].ID
			break
		}
		u, err := toUser(&models[i])
		if err != nil {
			return nil, err
		}
		list.Users = append(list.Users, u)
	}
	return list, nil
}

// ──────────────────────────────────────────────────
// Session store
// ──────────────────────────────────────────────────

func (s *Store) CreateSession(ctx context.Context, sess *session.Session) error {
	m := fromSession(sess)
	if _, err := s.pg.NewInsert(m).Exec(ctx); err != nil {
		return pgError(err)
	}
	sess.TokenHash = m.TokenHash.String
	sess.RefreshTokenHash = m.RefreshTokenHash.String
	return nil
}

func (s *Store) GetSession(ctx context.Context, sessionID id.SessionID) (*session.Session, error) {
	m := new(SessionModel)
	err := s.pg.NewSelect(m).Where("id = ?", sessionID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toSession(m)
}

func (s *Store) GetSessionByToken(ctx context.Context, token string) (*session.Session, error) {
	m, err := s.findSessionByCredential(ctx, "token_hash", "token", token)
	if err != nil {
		return nil, err
	}
	sess, err := toSession(m)
	if err != nil {
		return nil, err
	}
	sess.Token = token
	return sess, nil
}

func (s *Store) GetSessionByRefreshToken(ctx context.Context, refreshToken string) (*session.Session, error) {
	m, err := s.findSessionByCredential(ctx, "refresh_token_hash", "refresh_token", refreshToken)
	if err != nil {
		return nil, err
	}
	sess, err := toSession(m)
	if err != nil {
		return nil, err
	}
	sess.RefreshToken = refreshToken
	return sess, nil
}

func (s *Store) UpdateSession(ctx context.Context, sess *session.Session) error {
	now := time.Now()
	m := fromSession(sess)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	sess.UpdatedAt = now
	return nil
}

func (s *Store) RotateSession(ctx context.Context, sess *session.Session, expectedTokenHash string) (bool, error) {
	if expectedTokenHash == "" {
		return false, nil
	}
	// The caller's sess carries the rotated plaintext; drop the stale hashes
	// so fromSession derives fresh ones from it.
	sess.TokenHash = ""
	// The refresh hash is dropped only when a new refresh token was minted;
	// a rotation that keeps the refresh token (auto-refresh with the token
	// hidden from the client) carries no plaintext and must keep the hash.
	if sess.RefreshToken != "" {
		sess.RefreshTokenHash = ""
	}
	m := fromSession(sess)
	m.UpdatedAt = time.Now()
	// Compare-and-swap: only rotate if the stored access token hash is still
	// the pre-rotation value, so two concurrent refreshes cannot both win.
	res, err := s.pg.NewUpdate(m).WherePK().Where("token_hash = ?", expectedTokenHash).Exec(ctx)
	if err != nil {
		return false, pgError(err)
	}
	n, _ := res.RowsAffected() //nolint:errcheck // RowsAffected always succeeds for pgx
	if n > 0 {
		sess.TokenHash = m.TokenHash.String
		sess.RefreshTokenHash = m.RefreshTokenHash.String
	}
	return n > 0, nil
}

func (s *Store) TouchSession(ctx context.Context, sessionID id.SessionID, lastActivityAt, expiresAt time.Time) error {
	_, err := s.pg.NewUpdate((*SessionModel)(nil)).
		Set("last_activity_at = ?", lastActivityAt).
		Set("expires_at = ?", expiresAt).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", sessionID.String()).
		Exec(ctx)
	return pgError(err)
}

func (s *Store) MarkSessionMFAVerified(ctx context.Context, sessionID id.SessionID, at time.Time) error {
	res, err := s.pg.NewUpdate((*SessionModel)(nil)).
		Set("mfa_verified_at = ?", stampValue(at)).
		Set("updated_at = ?", time.Now()).
		Where("id = ?", sessionID.String()).
		Exec(ctx)
	if err != nil {
		return pgError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 { //nolint:errcheck // the driver always reports rows affected
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteSession(ctx context.Context, sessionID id.SessionID) error {
	_, err := s.pg.NewDelete((*SessionModel)(nil)).Where("id = ?", sessionID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) DeleteUserSessions(ctx context.Context, userID id.UserID) error {
	_, err := s.pg.NewDelete((*SessionModel)(nil)).Where("user_id = ?", userID.String()).Exec(ctx)
	return pgError(err)
}

// DeleteSessionsByGrant deletes every session issued under grantID, backed by
// idx_authsome_sessions_grant_id.
func (s *Store) DeleteSessionsByGrant(ctx context.Context, grantID id.AgentGrantID) error {
	if grantID.IsNil() {
		// grant_id is TEXT NOT NULL DEFAULT '' here, and a nil grantID also
		// stringifies to "" — so without this guard, a caller that failed to
		// resolve a real grant id would delete every human session in the
		// table (every non-agent row carries grant_id = '' too) instead of
		// doing nothing.
		return nil
	}
	// idx_authsome_sessions_grant_id is a PARTIAL index, WHERE grant_id <>
	// ''. A bare "grant_id = ?" predicate binds grantID.String() as a query
	// parameter, and Postgres's generic plan can't prove a bound parameter
	// is non-empty at plan time the way it can prove a literal is — so
	// nothing in the predicate itself lets the planner match the partial
	// index's own WHERE clause. Adding "AND grant_id <> ''" is redundant
	// with the guard above at the Go level (grantID.String() can't be empty
	// past this point) but is not redundant to the planner, which reasons
	// about the SQL text on its own; this is what actually lets it choose
	// the partial index instead of a sequential scan.
	_, err := s.pg.NewDelete((*SessionModel)(nil)).
		Where("grant_id = ?", grantID.String()).
		Where("grant_id <> ''").
		Exec(ctx)
	return pgError(err)
}

func (s *Store) ListUserSessions(ctx context.Context, userID id.UserID) ([]*session.Session, error) {
	var models []SessionModel
	err := s.pg.NewSelect(&models).
		Where("user_id = ?", userID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*session.Session, 0, len(models))
	for i := range models {
		sess, err := toSession(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, sess)
	}
	return result, nil
}

func (s *Store) ListSessions(ctx context.Context, limit int) ([]*session.Session, error) {
	var models []SessionModel
	q := s.pg.NewSelect(&models).
		OrderExpr("created_at DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	result := make([]*session.Session, 0, len(models))
	for i := range models {
		sess, err := toSession(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, sess)
	}
	return result, nil
}

// ListAppSessions implements session.AppLister.
func (s *Store) ListAppSessions(ctx context.Context, appID id.AppID, limit int) ([]*session.Session, error) {
	var models []SessionModel
	q := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	result := make([]*session.Session, 0, len(models))
	for i := range models {
		sess, err := toSession(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, sess)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Account store (verification + password reset)
// ──────────────────────────────────────────────────

func (s *Store) CreateVerification(ctx context.Context, v *account.Verification) error {
	m := fromVerification(v)
	if _, err := s.pg.NewInsert(m).Exec(ctx); err != nil {
		return pgError(err)
	}
	v.TokenHash = m.TokenHash.String
	return nil
}

func (s *Store) GetVerification(ctx context.Context, token string) (*account.Verification, error) {
	m := new(VerificationModel)
	legacy, err := s.selectByToken(ctx, m, token)
	if err != nil {
		return nil, err
	}
	if legacy {
		if upErr := s.upgradeLegacyToken(ctx, (*VerificationModel)(nil), m.ID, token); upErr != nil {
			return nil, upErr
		}
		m.Token = ""
	}
	v, err := toVerification(m)
	if err != nil {
		return nil, err
	}
	v.Token, v.TokenHash = token, store.HashToken(token)
	return v, nil
}

func (s *Store) ConsumeVerification(ctx context.Context, token string) error {
	// Zero rows means the token was missing or already consumed. Reporting
	// that as success let two concurrent redemptions of one token both
	// proceed; callers rely on ErrNotFound to reject the replay.
	consumed, err := s.consumeByToken(ctx, (*VerificationModel)(nil), token)
	if err != nil {
		return err
	}
	if !consumed {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) GetActiveEmailVerification(ctx context.Context, userID id.UserID) (*account.Verification, error) {
	m := new(VerificationModel)
	err := s.pg.NewSelect(m).
		Where("user_id = ?", userID.String()).
		Where("type = ?", string(account.VerificationEmail)).
		Where("consumed = FALSE").
		Where("expires_at > ?", time.Now()).
		OrderExpr("created_at DESC").
		Limit(1).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toVerification(m)
}

func (s *Store) UpdateVerification(ctx context.Context, v *account.Verification) error {
	_, err := s.pg.NewUpdate((*VerificationModel)(nil)).
		Set("attempts = ?", v.Attempts).
		Set("consumed = ?", v.Consumed).
		Where("id = ?", v.ID.String()).
		Exec(ctx)
	return pgError(err)
}

func (s *Store) CreatePasswordReset(ctx context.Context, pr *account.PasswordReset) error {
	m := fromPasswordReset(pr)
	if _, err := s.pg.NewInsert(m).Exec(ctx); err != nil {
		return pgError(err)
	}
	pr.TokenHash = m.TokenHash.String
	return nil
}

func (s *Store) GetPasswordReset(ctx context.Context, token string) (*account.PasswordReset, error) {
	m := new(PasswordResetModel)
	legacy, err := s.selectByToken(ctx, m, token)
	if err != nil {
		return nil, err
	}
	if legacy {
		if upErr := s.upgradeLegacyToken(ctx, (*PasswordResetModel)(nil), m.ID, token); upErr != nil {
			return nil, upErr
		}
		m.Token = ""
	}
	pr, err := toPasswordReset(m)
	if err != nil {
		return nil, err
	}
	pr.Token, pr.TokenHash = token, store.HashToken(token)
	return pr, nil
}

func (s *Store) ConsumePasswordReset(ctx context.Context, token string) error {
	_, err := s.consumeByToken(ctx, (*PasswordResetModel)(nil), token)
	return err
}

// ──────────────────────────────────────────────────
// Organization store
// ──────────────────────────────────────────────────

func (s *Store) CreateOrganization(ctx context.Context, o *organization.Organization) error {
	m := fromOrganization(o)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetOrganization(ctx context.Context, orgID id.OrgID) (*organization.Organization, error) {
	m := new(OrganizationModel)
	err := s.pg.NewSelect(m).Where("id = ?", orgID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toOrganization(m)
}

func (s *Store) GetOrganizationBySlug(ctx context.Context, appID id.AppID, slug string) (*organization.Organization, error) {
	m := new(OrganizationModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("slug = ?", slug).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toOrganization(m)
}

func (s *Store) UpdateOrganization(ctx context.Context, o *organization.Organization) error {
	now := time.Now()
	m := fromOrganization(o)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	o.UpdatedAt = now
	return nil
}

func (s *Store) DeleteOrganization(ctx context.Context, orgID id.OrgID) error {
	_, err := s.pg.NewDelete((*OrganizationModel)(nil)).Where("id = ?", orgID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListOrganizations(ctx context.Context, appID id.AppID) ([]*organization.Organization, error) {
	var models []OrganizationModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toOrganizations(models)
}

func (s *Store) ListUserOrganizations(ctx context.Context, userID id.UserID) ([]*organization.Organization, error) {
	var models []OrganizationModel
	err := s.pg.NewSelect(&models).
		Join("JOIN", "authsome_members AS mem", "mem.org_id = o.id").
		Where("mem.user_id = ?", userID.String()).
		OrderExpr("o.created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toOrganizations(models)
}

func toOrganizations(models []OrganizationModel) ([]*organization.Organization, error) {
	result := make([]*organization.Organization, 0, len(models))
	for i := range models {
		o, err := toOrganization(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, o)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Member store
// ──────────────────────────────────────────────────

func (s *Store) CreateMember(ctx context.Context, m *organization.Member) error {
	model := fromMember(m)
	_, err := s.pg.NewInsert(model).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetMember(ctx context.Context, memberID id.MemberID) (*organization.Member, error) {
	m := new(MemberModel)
	err := s.pg.NewSelect(m).Where("id = ?", memberID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toMember(m)
}

func (s *Store) GetMemberByUserAndOrg(ctx context.Context, userID id.UserID, orgID id.OrgID) (*organization.Member, error) {
	m := new(MemberModel)
	err := s.pg.NewSelect(m).
		Where("user_id = ?", userID.String()).
		Where("org_id = ?", orgID.String()).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toMember(m)
}

func (s *Store) UpdateMember(ctx context.Context, mem *organization.Member) error {
	now := time.Now()
	m := fromMember(mem)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	mem.UpdatedAt = now
	return nil
}

func (s *Store) DeleteMember(ctx context.Context, memberID id.MemberID) error {
	_, err := s.pg.NewDelete((*MemberModel)(nil)).Where("id = ?", memberID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListMembers(ctx context.Context, orgID id.OrgID) ([]*organization.Member, error) {
	var models []MemberModel
	err := s.pg.NewSelect(&models).
		Where("org_id = ?", orgID.String()).
		OrderExpr("created_at ASC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*organization.Member, 0, len(models))
	for i := range models {
		mem, err := toMember(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, mem)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Invitation store
// ──────────────────────────────────────────────────

func (s *Store) CreateInvitation(ctx context.Context, inv *organization.Invitation) error {
	m := fromInvitation(inv)
	if _, err := s.pg.NewInsert(m).Exec(ctx); err != nil {
		return pgError(err)
	}
	inv.TokenHash = m.TokenHash.String
	return nil
}

func (s *Store) GetInvitation(ctx context.Context, invID id.InvitationID) (*organization.Invitation, error) {
	m := new(InvitationModel)
	err := s.pg.NewSelect(m).Where("id = ?", invID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toInvitation(m)
}

func (s *Store) GetInvitationByToken(ctx context.Context, token string) (*organization.Invitation, error) {
	m := new(InvitationModel)
	legacy, err := s.selectByToken(ctx, m, token)
	if err != nil {
		return nil, err
	}
	if legacy {
		if upErr := s.upgradeLegacyToken(ctx, (*InvitationModel)(nil), m.ID, token); upErr != nil {
			return nil, upErr
		}
		m.Token = ""
	}
	inv, err := toInvitation(m)
	if err != nil {
		return nil, err
	}
	inv.Token, inv.TokenHash = token, store.HashToken(token)
	return inv, nil
}

func (s *Store) UpdateInvitation(ctx context.Context, inv *organization.Invitation) error {
	m := fromInvitation(inv)
	_, err := s.pg.NewUpdate(m).WherePK().Exec(ctx)
	return pgError(err)
}

func (s *Store) DeleteInvitation(ctx context.Context, invID id.InvitationID) error {
	_, err := s.pg.NewDelete((*InvitationModel)(nil)).Where("id = ?", invID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListInvitations(ctx context.Context, orgID id.OrgID) ([]*organization.Invitation, error) {
	var models []InvitationModel
	err := s.pg.NewSelect(&models).
		Where("org_id = ?", orgID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*organization.Invitation, 0, len(models))
	for i := range models {
		inv, err := toInvitation(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, inv)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Team store
// ──────────────────────────────────────────────────

func (s *Store) CreateTeam(ctx context.Context, t *organization.Team) error {
	m := fromTeam(t)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetTeam(ctx context.Context, teamID id.TeamID) (*organization.Team, error) {
	m := new(TeamModel)
	err := s.pg.NewSelect(m).Where("id = ?", teamID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toTeam(m)
}

func (s *Store) UpdateTeam(ctx context.Context, t *organization.Team) error {
	now := time.Now()
	m := fromTeam(t)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	t.UpdatedAt = now
	return nil
}

func (s *Store) DeleteTeam(ctx context.Context, teamID id.TeamID) error {
	_, err := s.pg.NewDelete((*TeamModel)(nil)).Where("id = ?", teamID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListTeams(ctx context.Context, orgID id.OrgID) ([]*organization.Team, error) {
	var models []TeamModel
	err := s.pg.NewSelect(&models).
		Where("org_id = ?", orgID.String()).
		OrderExpr("name ASC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*organization.Team, 0, len(models))
	for i := range models {
		t, err := toTeam(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Device store
// ──────────────────────────────────────────────────

func (s *Store) CreateDevice(ctx context.Context, d *device.Device) error {
	m := fromDevice(d)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetDevice(ctx context.Context, deviceID id.DeviceID) (*device.Device, error) {
	m := new(DeviceModel)
	err := s.pg.NewSelect(m).Where("id = ?", deviceID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toDevice(m)
}

func (s *Store) GetDeviceByFingerprint(ctx context.Context, userID id.UserID, fingerprint string) (*device.Device, error) {
	m := new(DeviceModel)
	err := s.pg.NewSelect(m).
		Where("user_id = ?", userID.String()).
		Where("fingerprint = ?", fingerprint).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toDevice(m)
}

func (s *Store) UpdateDevice(ctx context.Context, d *device.Device) error {
	now := time.Now()
	m := fromDevice(d)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	d.UpdatedAt = now
	return nil
}

func (s *Store) DeleteDevice(ctx context.Context, deviceID id.DeviceID) error {
	_, err := s.pg.NewDelete((*DeviceModel)(nil)).Where("id = ?", deviceID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListUserDevices(ctx context.Context, userID id.UserID) ([]*device.Device, error) {
	var models []DeviceModel
	err := s.pg.NewSelect(&models).
		Where("user_id = ?", userID.String()).
		OrderExpr("last_seen_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*device.Device, 0, len(models))
	for i := range models {
		d, err := toDevice(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, nil
}

func (s *Store) ListDevices(ctx context.Context, limit int) ([]*device.Device, error) {
	var models []DeviceModel
	q := s.pg.NewSelect(&models).
		OrderExpr("last_seen_at DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	result := make([]*device.Device, 0, len(models))
	for i := range models {
		d, err := toDevice(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, nil
}

// ListAppDevices implements device.AppLister.
func (s *Store) ListAppDevices(ctx context.Context, appID id.AppID, limit int) ([]*device.Device, error) {
	var models []DeviceModel
	q := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("last_seen_at DESC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(ctx); err != nil {
		return nil, pgError(err)
	}
	result := make([]*device.Device, 0, len(models))
	for i := range models {
		d, err := toDevice(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Webhook store
// ──────────────────────────────────────────────────

func (s *Store) CreateWebhook(ctx context.Context, w *webhook.Webhook) error {
	m := fromWebhook(w)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetWebhook(ctx context.Context, webhookID id.WebhookID) (*webhook.Webhook, error) {
	m := new(WebhookModel)
	err := s.pg.NewSelect(m).Where("id = ?", webhookID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toWebhook(m)
}

func (s *Store) UpdateWebhook(ctx context.Context, w *webhook.Webhook) error {
	now := time.Now()
	m := fromWebhook(w)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	w.UpdatedAt = now
	return nil
}

func (s *Store) DeleteWebhook(ctx context.Context, webhookID id.WebhookID) error {
	_, err := s.pg.NewDelete((*WebhookModel)(nil)).Where("id = ?", webhookID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListWebhooks(ctx context.Context, appID id.AppID) ([]*webhook.Webhook, error) {
	var models []WebhookModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*webhook.Webhook, 0, len(models))
	for i := range models {
		w, err := toWebhook(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Notification store
// ──────────────────────────────────────────────────

func (s *Store) CreateNotification(ctx context.Context, n *notification.Notification) error {
	m := fromNotification(n)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetNotification(ctx context.Context, notifID id.NotificationID) (*notification.Notification, error) {
	m := new(NotificationModel)
	err := s.pg.NewSelect(m).Where("id = ?", notifID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toNotification(m)
}

func (s *Store) MarkSent(ctx context.Context, notifID id.NotificationID) error {
	now := time.Now()
	_, err := s.pg.NewUpdate((*NotificationModel)(nil)).
		Set("sent = TRUE").
		Set("sent_at = ?", now).
		Where("id = ?", notifID.String()).
		Exec(ctx)
	return pgError(err)
}

func (s *Store) ListUserNotifications(ctx context.Context, userID id.UserID) ([]*notification.Notification, error) {
	var models []NotificationModel
	err := s.pg.NewSelect(&models).
		Where("user_id = ?", userID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*notification.Notification, 0, len(models))
	for i := range models {
		n, err := toNotification(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, n)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// API Key store
// ──────────────────────────────────────────────────

func (s *Store) CreateAPIKey(ctx context.Context, k *apikey.APIKey) error {
	m := fromAPIKey(k)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetAPIKey(ctx context.Context, keyID id.APIKeyID) (*apikey.APIKey, error) {
	m := new(APIKeyModel)
	err := s.pg.NewSelect(m).Where("id = ?", keyID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toAPIKey(m)
}

func (s *Store) GetAPIKeyByPrefix(ctx context.Context, appID id.AppID, prefix string) (*apikey.APIKey, error) {
	m := new(APIKeyModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("key_prefix = ?", prefix).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toAPIKey(m)
}

func (s *Store) FindByPrefix(ctx context.Context, prefix string) (*apikey.APIKey, error) {
	m := new(APIKeyModel)
	err := s.pg.NewSelect(m).Where("key_prefix = ?", prefix).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toAPIKey(m)
}

func (s *Store) GetAPIKeyByPublicKey(ctx context.Context, appID id.AppID, publicKey string) (*apikey.APIKey, error) {
	m := new(APIKeyModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("public_key = ?", publicKey).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toAPIKey(m)
}

func (s *Store) UpdateAPIKey(ctx context.Context, k *apikey.APIKey) error {
	now := time.Now()
	m := fromAPIKey(k)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	k.UpdatedAt = now
	return nil
}

// TouchAPIKey writes last_used_at alone.
func (s *Store) TouchAPIKey(ctx context.Context, keyID id.APIKeyID, at time.Time) error {
	res, err := s.pg.NewUpdate((*APIKeyModel)(nil)).
		Set("last_used_at = ?", at).
		Where("id = ?", keyID.String()).
		Exec(ctx)
	if err != nil {
		return pgError(err)
	}
	if n, _ := res.RowsAffected(); n == 0 { //nolint:errcheck // the driver always reports rows affected
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteAPIKey(ctx context.Context, keyID id.APIKeyID) error {
	_, err := s.pg.NewDelete((*APIKeyModel)(nil)).Where("id = ?", keyID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListAPIKeysByApp(ctx context.Context, appID id.AppID) ([]*apikey.APIKey, error) {
	var models []APIKeyModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*apikey.APIKey, 0, len(models))
	for i := range models {
		k, err := toAPIKey(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, k)
	}
	return result, nil
}

func (s *Store) ListAPIKeysByUser(ctx context.Context, appID id.AppID, userID id.UserID) ([]*apikey.APIKey, error) {
	var models []APIKeyModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		Where("user_id = ?", userID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*apikey.APIKey, 0, len(models))
	for i := range models {
		k, err := toAPIKey(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, k)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Environment store
// ──────────────────────────────────────────────────

func (s *Store) CreateEnvironment(ctx context.Context, e *environment.Environment) error {
	m := fromEnvironment(e)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetEnvironment(ctx context.Context, envID id.EnvironmentID) (*environment.Environment, error) {
	m := new(EnvironmentModel)
	err := s.pg.NewSelect(m).Where("id = ?", envID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toEnvironment(m)
}

func (s *Store) GetEnvironmentBySlug(ctx context.Context, appID id.AppID, slug string) (*environment.Environment, error) {
	m := new(EnvironmentModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("slug = ?", slug).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toEnvironment(m)
}

func (s *Store) GetDefaultEnvironment(ctx context.Context, appID id.AppID) (*environment.Environment, error) {
	m := new(EnvironmentModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("is_default = TRUE").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toEnvironment(m)
}

func (s *Store) UpdateEnvironment(ctx context.Context, e *environment.Environment) error {
	now := time.Now()
	m := fromEnvironment(e)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	e.UpdatedAt = now
	return nil
}

func (s *Store) DeleteEnvironment(ctx context.Context, envID id.EnvironmentID) error {
	m := new(EnvironmentModel)
	err := s.pg.NewSelect(m).Where("id = ?", envID.String()).Scan(ctx)
	if err != nil {
		return pgError(err)
	}
	if m.IsDefault {
		return fmt.Errorf("authsome/postgres: cannot delete the default environment")
	}
	_, err = s.pg.NewDelete((*EnvironmentModel)(nil)).Where("id = ?", envID.String()).Exec(ctx)
	return pgError(err)
}

func (s *Store) ListEnvironments(ctx context.Context, appID id.AppID) ([]*environment.Environment, error) {
	var models []EnvironmentModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at ASC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*environment.Environment, 0, len(models))
	for i := range models {
		e, err := toEnvironment(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, nil
}

func (s *Store) SetDefaultEnvironment(ctx context.Context, appID id.AppID, envID id.EnvironmentID) error {
	_, err := s.pg.NewUpdate((*EnvironmentModel)(nil)).
		Set("is_default = FALSE").
		Where("app_id = ?", appID.String()).
		Where("is_default = TRUE").
		Exec(ctx)
	if err != nil {
		return pgError(err)
	}
	_, err = s.pg.NewUpdate((*EnvironmentModel)(nil)).
		Set("is_default = TRUE").
		Where("id = ?", envID.String()).
		Exec(ctx)
	return pgError(err)
}

// ──────────────────────────────────────────────────
// FormConfig store
// ──────────────────────────────────────────────────

func (s *Store) CreateFormConfig(ctx context.Context, fc *formconfig.FormConfig) error {
	m := fromFormConfig(fc)
	_, err := s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) GetFormConfig(ctx context.Context, appID id.AppID, formType string) (*formconfig.FormConfig, error) {
	m := new(FormConfigModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Where("form_type = ?", formType).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toFormConfig(m)
}

func (s *Store) UpdateFormConfig(ctx context.Context, fc *formconfig.FormConfig) error {
	now := time.Now()
	m := fromFormConfig(fc)
	m.UpdatedAt = now
	if _, err := s.pg.NewUpdate(m).WherePK().Exec(ctx); err != nil {
		return pgError(err)
	}
	fc.UpdatedAt = now
	return nil
}

func (s *Store) DeleteFormConfig(ctx context.Context, appID id.AppID, formType string) error {
	_, err := s.pg.NewDelete((*FormConfigModel)(nil)).
		Where("app_id = ?", appID.String()).
		Where("form_type = ?", formType).
		Exec(ctx)
	return pgError(err)
}

func (s *Store) ListFormConfigs(ctx context.Context, appID id.AppID) ([]*formconfig.FormConfig, error) {
	var models []FormConfigModel
	err := s.pg.NewSelect(&models).
		Where("app_id = ?", appID.String()).
		OrderExpr("created_at DESC").
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	result := make([]*formconfig.FormConfig, 0, len(models))
	for i := range models {
		fc, err := toFormConfig(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, fc)
	}
	return result, nil
}

// ──────────────────────────────────────────────────
// Branding store
// ──────────────────────────────────────────────────

func (s *Store) GetBranding(ctx context.Context, orgID id.OrgID) (*formconfig.BrandingConfig, error) {
	m := new(BrandingConfigModel)
	err := s.pg.NewSelect(m).Where("org_id = ?", orgID.String()).Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return toBrandingConfig(m)
}

func (s *Store) SaveBranding(ctx context.Context, b *formconfig.BrandingConfig) error {
	// Try update first; if no rows affected, insert.
	m := fromBrandingConfig(b)
	m.UpdatedAt = time.Now()
	res, err := s.pg.NewUpdate(m).WherePK().Exec(ctx)
	if err != nil {
		return pgError(err)
	}
	n, _ := res.RowsAffected() //nolint:errcheck // driver always returns valid count
	if n > 0 {
		return nil
	}
	_, err = s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) DeleteBranding(ctx context.Context, orgID id.OrgID) error {
	_, err := s.pg.NewDelete((*BrandingConfigModel)(nil)).Where("org_id = ?", orgID.String()).Exec(ctx)
	return pgError(err)
}

// ──────────────────────────────────────────────────
// AppSessionConfig store
// ──────────────────────────────────────────────────

func (s *Store) GetAppSessionConfig(ctx context.Context, appID id.AppID) (*appsessionconfig.Config, error) {
	m := new(AppSessionConfigModel)
	err := s.pg.NewSelect(m).Where("app_id = ?", appID.String()).Scan(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, appsessionconfig.ErrNotFound
		}
		return nil, err
	}
	return toAppSessionConfig(m)
}

func (s *Store) SetAppSessionConfig(ctx context.Context, cfg *appsessionconfig.Config) error {
	if cfg.ID.IsNil() {
		cfg.ID = id.NewAppSessionConfigID()
	}
	now := time.Now()
	cfg.UpdatedAt = now
	if cfg.CreatedAt.IsZero() {
		cfg.CreatedAt = now
	}
	m := fromAppSessionConfig(cfg)
	// Try update first; if no rows affected, insert.
	res, err := s.pg.NewUpdate(m).Where("app_id = ?", cfg.AppID.String()).Exec(ctx)
	if err != nil {
		return pgError(err)
	}
	n, _ := res.RowsAffected() //nolint:errcheck // driver always returns valid count
	if n > 0 {
		return nil
	}
	_, err = s.pg.NewInsert(m).Exec(ctx)
	return pgError(err)
}

func (s *Store) DeleteAppSessionConfig(ctx context.Context, appID id.AppID) error {
	_, err := s.pg.NewDelete((*AppSessionConfigModel)(nil)).Where("app_id = ?", appID.String()).Exec(ctx)
	return pgError(err)
}

// ──────────────────────────────────────────────────
// App Client Config Store
// ──────────────────────────────────────────────────

func (s *Store) GetAppClientConfig(ctx context.Context, appID id.AppID) (*appclientconfig.Config, error) {
	m := new(AppClientConfigModel)
	err := s.pg.NewSelect(m).
		Where("app_id = ?", appID.String()).
		Scan(ctx)
	if err != nil {
		return nil, appclientconfig.ErrNotFound
	}
	return fromAppClientConfigModel(m)
}

func (s *Store) SetAppClientConfig(ctx context.Context, cfg *appclientconfig.Config) error {
	if cfg.ID.IsNil() {
		cfg.ID = id.NewAppClientConfigID()
	}
	if cfg.CreatedAt.IsZero() {
		cfg.CreatedAt = time.Now()
	}
	cfg.UpdatedAt = time.Now()

	m := toAppClientConfigModel(cfg)

	// Try update by app_id first.
	res, err := s.pg.NewUpdate(m).
		Where("app_id = ?", m.AppID).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: set app client config (update): %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 { //nolint:errcheck // RowsAffected always succeeds for pgx
		return nil
	}

	// No existing row — insert.
	_, err = s.pg.NewInsert(m).Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: set app client config (insert): %w", err)
	}
	return nil
}

func (s *Store) DeleteAppClientConfig(ctx context.Context, appID id.AppID) error {
	res, err := s.pg.NewDelete((*AppClientConfigModel)(nil)).
		Where("app_id = ?", appID.String()).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: delete app client config: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 { //nolint:errcheck // RowsAffected always succeeds for pgx
		return appclientconfig.ErrNotFound
	}
	return nil
}

// ──────────────────────────────────────────────────
// Settings Store
// ──────────────────────────────────────────────────

func (s *Store) GetSetting(ctx context.Context, key string, scope settings.Scope, scopeID string) (*settings.Setting, error) {
	m := new(SettingModel)
	err := s.pg.NewSelect(m).
		Where("key = ?", key).
		Where("scope = ?", string(scope)).
		Where("scope_id = ?", scopeID).
		Scan(ctx)
	if err != nil {
		return nil, pgError(err)
	}
	return fromSettingModel(m)
}

func (s *Store) SetSetting(ctx context.Context, st *settings.Setting) error {
	m := toSettingModel(st)

	// Try update by (key, scope, scope_id) first.
	res, err := s.pg.NewUpdate(m).
		Where("key = ?", m.Key).
		Where("scope = ?", m.Scope).
		Where("scope_id = ?", m.ScopeID).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: set setting (update): %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 { //nolint:errcheck // RowsAffected always succeeds for pgx
		return nil
	}

	// No existing row — insert.
	_, err = s.pg.NewInsert(m).Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: set setting (insert): %w", err)
	}
	return nil
}

func (s *Store) DeleteSetting(ctx context.Context, key string, scope settings.Scope, scopeID string) error {
	_, err := s.pg.NewDelete((*SettingModel)(nil)).
		Where("key = ?", key).
		Where("scope = ?", string(scope)).
		Where("scope_id = ?", scopeID).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: delete setting: %w", err)
	}
	return nil
}

func (s *Store) ListSettings(ctx context.Context, opts settings.ListOpts) ([]*settings.Setting, error) {
	var models []SettingModel

	q := s.pg.NewSelect(&models)
	if opts.Namespace != "" {
		q = q.Where("namespace = ?", opts.Namespace)
	}
	if opts.Scope != "" {
		q = q.Where("scope = ?", string(opts.Scope))
	}
	if opts.ScopeID != "" {
		q = q.Where("scope_id = ?", opts.ScopeID)
	}
	if opts.AppID != "" {
		q = q.Where("app_id = ?", opts.AppID)
	}
	if opts.OrgID != "" {
		q = q.Where("org_id = ?", opts.OrgID)
	}
	q = q.OrderExpr("created_at DESC")
	if opts.Limit > 0 {
		q = q.Limit(opts.Limit)
	}
	if opts.Offset > 0 {
		q = q.Offset(opts.Offset)
	}

	if err := q.Scan(ctx); err != nil {
		return nil, fmt.Errorf("authsome/postgres: list settings: %w", err)
	}

	result := make([]*settings.Setting, 0, len(models))
	for i := range models {
		st, err := fromSettingModel(&models[i])
		if err != nil {
			return nil, err
		}
		result = append(result, st)
	}
	return result, nil
}

func (s *Store) ResolveSettings(ctx context.Context, key string, opts settings.ResolveOpts) ([]*settings.Setting, error) {
	// Resolve each scope level individually, then merge and sort.
	type scopeQuery struct {
		scope   settings.Scope
		scopeID string
	}
	queries := []scopeQuery{
		{settings.ScopeGlobal, ""},
	}
	if opts.AppID != "" {
		queries = append(queries, scopeQuery{settings.ScopeApp, opts.AppID})
	}
	if opts.OrgID != "" {
		queries = append(queries, scopeQuery{settings.ScopeOrg, opts.OrgID})
	}
	if opts.UserID != "" {
		queries = append(queries, scopeQuery{settings.ScopeUser, opts.UserID})
	}

	var result []*settings.Setting
	for _, sq := range queries {
		st, err := s.GetSetting(ctx, key, sq.scope, sq.scopeID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			return nil, err
		}
		result = append(result, st)
	}

	// Sort by scope priority (global=1, app=2, org=3, user=4).
	for i := 0; i < len(result); i++ {
		for j := i + 1; j < len(result); j++ {
			if settings.ScopePriority(result[i].Scope) > settings.ScopePriority(result[j].Scope) {
				result[i], result[j] = result[j], result[i]
			}
		}
	}

	return result, nil
}

func (s *Store) BatchResolve(ctx context.Context, keys []string, opts settings.ResolveOpts) (map[string][]*settings.Setting, error) {
	result := make(map[string][]*settings.Setting, len(keys))
	for _, key := range keys {
		resolved, err := s.ResolveSettings(ctx, key, opts)
		if err != nil {
			return nil, err
		}
		if len(resolved) > 0 {
			result[key] = resolved
		}
	}
	return result, nil
}

func (s *Store) DeleteSettingsByNamespace(ctx context.Context, namespace string) error {
	_, err := s.pg.NewDelete((*SettingModel)(nil)).
		Where("namespace = ?", namespace).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("authsome/postgres: delete settings by namespace: %w", err)
	}
	return nil
}

// ──────────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────────

// pgError maps low-level pg failures to the package-level sentinels
// the rest of the codebase reasons about. Without this, a unique-
// constraint violation on the (app_id, email) or (app_id, username)
// index bubbles up as a 500 carrying the raw constraint name and the
// colliding key value — leaking schema details and signaling that
// the email/username exists.
//
// Recognized translations:
//   - sql.ErrNoRows                  → store.ErrNotFound
//   - 23505 unique_violation on the
//     email index                    → account.ErrEmailTaken
//   - 23505 on the username index    → account.ErrUsernameTaken
//   - other 23505                    → store.ErrConflict (generic 409)
//
// Other errors pass through unchanged so unexpected failures still
// surface their root cause in logs.
func pgError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	// pgx surfaces the SQLSTATE via PgError.Code. We match by string
	// since the codebase doesn't import pgx/pgconn directly elsewhere
	// and a nil-safe substring check survives any wrapping the grove
	// layer adds.
	msg := err.Error()
	if strings.Contains(msg, "SQLSTATE 23505") || strings.Contains(msg, "duplicate key value") {
		switch {
		case strings.Contains(msg, "username"):
			return account.ErrUsernameTaken
		case strings.Contains(msg, "email"):
			return account.ErrEmailTaken
		default:
			return store.ErrConflict
		}
	}
	return err
}

// WithTx is a best-effort no-op wrapper for now. Real backend transactions
// require plumbing driver.Tx through every Store method, which is a multi-
// day refactor deferred to a follow-up PR. Callers that need true atomic
// cascade semantics should use the dedicated DeleteOrganizationCascade
// method below — it uses PgTx natively without requiring the full
// every-method-takes-a-tx refactor.
func (s *Store) WithTx(_ context.Context, fn func(tx organization.Store) error) error {
	return fn(s)
}

// DeleteOrganizationCascade deletes the organization and all of its
// dependent rows (members, teams, invitations) inside a single PgTx.
// On any error the entire cascade rolls back; the orgs table is the
// last delete so a failure mid-cascade leaves the org row visible
// (callers can retry).
func (s *Store) DeleteOrganizationCascade(ctx context.Context, orgID id.OrgID) error {
	ptx, err := s.pg.BeginTxQuery(ctx, nil)
	if err != nil {
		return fmt.Errorf("authsome/postgres: begin tx for org cascade: %w", err)
	}
	// defer Rollback after Commit is a no-op (the driver returns sql.ErrTxDone
	// which we intentionally swallow — this is the standard Go pattern).
	defer func() { _ = ptx.Rollback() }() //nolint:errcheck // best-effort rollback after commit

	orgIDStr := orgID.String()

	if _, err := ptx.NewDelete(&MemberModel{}).Where("org_id = ?", orgIDStr).Exec(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: delete members: %w", pgError(err))
	}
	if _, err := ptx.NewDelete(&TeamModel{}).Where("org_id = ?", orgIDStr).Exec(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: delete teams: %w", pgError(err))
	}
	if _, err := ptx.NewDelete(&InvitationModel{}).Where("org_id = ?", orgIDStr).Exec(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: delete invitations: %w", pgError(err))
	}
	if _, err := ptx.NewDelete(&OrganizationModel{}).Where("id = ?", orgIDStr).Exec(ctx); err != nil {
		return fmt.Errorf("authsome/postgres: delete org row: %w", pgError(err))
	}

	if err := ptx.Commit(); err != nil {
		return fmt.Errorf("authsome/postgres: commit org cascade: %w", err)
	}
	return nil
}

// stampValue is the column value for a session's MFA stamp: NULL for the
// zero time, which clears it.
func stampValue(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}
