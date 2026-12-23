package session

import (
	"context"
	"time"

	"github.com/xraph/authsome/page"

	"github.com/xraph/authsome/id"
)

// RevokedRefreshToken records a previously-rotated or replay-flagged
// refresh token. The raw token is NEVER stored — only its SHA-256 hash.
type RevokedRefreshToken struct {
	TokenHash string             // hex-encoded SHA-256 of the original refresh token
	FamilyID  id.SessionFamilyID // family the original token belonged to
	RevokedAt time.Time
	Reason    string // "rotated" | "replay_detected" | "logout"
}

// Revocation reason constants for RevokedRefreshToken.Reason.
const (
	RevokeReasonRotated          = "rotated"
	RevokeReasonReplayDetected   = "replay_detected"
	RevokeReasonLogout           = "logout"
	RevokeReasonFamilyRevocation = "family_revocation"
)

// Store defines the persistence interface for session operations.
type Store interface {
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, sessionID id.SessionID) (*Session, error)
	GetSessionByToken(ctx context.Context, token string) (*Session, error)
	GetSessionByRefreshToken(ctx context.Context, refreshToken string) (*Session, error)
	UpdateSession(ctx context.Context, s *Session) error
	// RotateSession atomically persists s only if the stored row's access token
	// hash still equals expectedTokenHash (store.HashToken of the pre-rotation
	// plaintext, which s.TokenHash carries after a lookup). It reports true when the row was updated and
	// false when no row matched — meaning a concurrent refresh already rotated
	// this session. This compare-and-swap serializes concurrent refresh-token
	// rotations so only one caller can "win"; the others are refused rather than
	// returning tokens that were never persisted (the refresh TOCTOU fix).
	RotateSession(ctx context.Context, s *Session, expectedTokenHash string) (bool, error)
	// TouchSession performs a lightweight update of last_activity_at, expires_at,
	// and updated_at without rewriting the entire session row.
	TouchSession(ctx context.Context, sessionID id.SessionID, lastActivityAt, expiresAt time.Time) error
	// MarkSessionMFAVerified sets only mfa_verified_at (and updated_at). It
	// never rewrites the row, so it cannot clobber a token rotation that lands
	// at the same moment. The zero time clears the stamp.
	MarkSessionMFAVerified(ctx context.Context, sessionID id.SessionID, at time.Time) error
	DeleteSession(ctx context.Context, sessionID id.SessionID) error
	DeleteUserSessions(ctx context.Context, userID id.UserID) error
	// DeleteSessionsByGrant deletes every session issued under grantID. An
	// agent session carries the delegating human's UserID (see Session.GrantID
	// below), so revoking the grant that authorized it must also delete the
	// session itself: otherwise it keeps authenticating as that human on any
	// route not guarded by agentauth's own scope check until it separately
	// expires.
	DeleteSessionsByGrant(ctx context.Context, grantID id.AgentGrantID) error
	ListUserSessions(ctx context.Context, userID id.UserID) ([]*Session, error)
	// ListUserSessionsPage is the bounded twin for the request path.
	ListUserSessionsPage(ctx context.Context, userID id.UserID, opts page.Opts) (page.Page[*Session], error)
	// ListSessions returns the most recent sessions across all users, up to limit.
	ListSessions(ctx context.Context, limit int) ([]*Session, error)

	// IsRefreshTokenRevoked reports whether the given hash is in the revoked
	// set. Used to detect replay on every refresh exchange.
	IsRefreshTokenRevoked(ctx context.Context, tokenHash string) (bool, error)

	// MarkRefreshTokenRevoked persists a hash as revoked. Called on every
	// successful rotation (the OLD token's hash is recorded with
	// reason="rotated") and on replay detection (reason="replay_detected").
	// Idempotent — duplicate inserts succeed silently.
	MarkRefreshTokenRevoked(ctx context.Context, tokenHash string, familyID id.SessionFamilyID, reason string) error

	// GetRevokedRefreshTokenFamily looks up the family bound to a
	// previously-rotated token. Used to identify which sessions to
	// cascade-revoke when a replay is detected.
	GetRevokedRefreshTokenFamily(ctx context.Context, tokenHash string) (id.SessionFamilyID, error)

	// RevokeRefreshTokenFamily revokes every session sharing the given
	// family. Called on replay detection so a leaked token doesn't keep
	// working through siblings.
	RevokeRefreshTokenFamily(ctx context.Context, familyID id.SessionFamilyID, reason string) error

	// MarkRefreshTokenReplayed upgrades an already-revoked token's reason to
	// "replay_detected" and reports whether this call performed that transition
	// (i.e. the token was not already flagged as replayed). It is the
	// idempotency guard for replay handling: the engine cascade-revokes the
	// family and emits the security alert only when firstReplay is true, so a
	// client stuck re-presenting a dead token yields exactly one alert instead
	// of one per attempt. The token must already be in the revoked set.
	MarkRefreshTokenReplayed(ctx context.Context, tokenHash string) (firstReplay bool, err error)
}

// AppLister is implemented by stores that can list one app's sessions. It is
// optional, so a store written against Store keeps compiling: without it the
// engine lists sessions across apps and drops the foreign ones, which can miss
// an app's older sessions on a busy deployment.
type AppLister interface {
	// ListAppSessions returns the app's most recent sessions, up to limit.
	ListAppSessions(ctx context.Context, appID id.AppID, limit int) ([]*Session, error)
}
