package authsome

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	log "github.com/xraph/go-utils/log"

	"github.com/xraph/forge"
	"github.com/xraph/warden"
	wardenassign "github.com/xraph/warden/assignment"
	wardenid "github.com/xraph/warden/id"

	"github.com/xraph/authsome/account"
	"github.com/xraph/authsome/apikey"
	"github.com/xraph/authsome/app"
	"github.com/xraph/authsome/bridge"
	"github.com/xraph/authsome/device"
	"github.com/xraph/authsome/dpop"
	"github.com/xraph/authsome/environment"
	"github.com/xraph/authsome/formconfig"
	"github.com/xraph/authsome/hook"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/internal/telemetry"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/page"
	"github.com/xraph/authsome/principal"
	"github.com/xraph/authsome/rbac"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/settings"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/tokenformat"
	"github.com/xraph/authsome/user"
	"github.com/xraph/authsome/webhook"
)

// SignUp creates a new user account and returns the user + session.
func (e *Engine) SignUp(ctx context.Context, req *account.SignUpRequest) (*user.User, *session.Session, error) {
	return e.signUp(ctx, req, false)
}

// SignUpPasswordless creates an account with no password, for sign-up flows
// where the user proves their inbox instead (a magic link or an emailed
// code). It runs the same path as SignUp: the app and sign-up-enabled
// checks, email normalization, BeforeSignUp hooks (waitlist and the like),
// custom form fields, email and username uniqueness, BeforeUserCreate and
// AfterUserCreate, the default role, AfterSignUp, and the sign-up audit
// event. It skips the password policy, the breach check and the hash, and
// mints no session and no email-verification code: the caller delivers its
// own proof of the inbox and signs the user in once it comes back.
//
// req.Password is ignored. The user can set one later through forgot and
// reset password. A disabled sign-up returns account.ErrSignUpDisabled and
// a refusal by a BeforeSignUp hook wraps account.ErrSignUpRefused; an
// address that already has an account returns account.ErrEmailTaken.
func (e *Engine) SignUpPasswordless(ctx context.Context, req *account.SignUpRequest) (*user.User, error) {
	u, _, err := e.signUp(ctx, req, true)
	return u, err
}

func (e *Engine) signUp(ctx context.Context, req *account.SignUpRequest, passwordless bool) (*user.User, *session.Session, error) {
	if err := e.requireStarted(); err != nil {
		return nil, nil, err
	}
	if passwordless {
		req.Password = ""
	}

	// Defense-in-depth: validate that the AppID points to an existing
	// app. The publishable-key middleware already guarantees this when
	// pk_* is on the request, but a server-to-server caller may supply
	// req.AppID directly without that middleware ever running. Without
	// this check, an arbitrary AppID would be silently written onto the
	// user row, producing orphaned users that no app can list or admin.
	if req.AppID.IsNil() {
		return nil, nil, fmt.Errorf("authsome: signup: app id is required")
	}
	if _, getErr := e.store.GetApp(ctx, req.AppID); getErr != nil {
		if errors.Is(getErr, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("authsome: signup: app %s not found", req.AppID)
		}
		return nil, nil, fmt.Errorf("authsome: signup: load app: %w", getErr)
	}

	// Check if signup is disabled for this app.
	if e.signUpDisabled(ctx, req.AppID) {
		return nil, nil, fmt.Errorf("authsome: signup is disabled for this application: %w", account.ErrSignUpDisabled)
	}

	// Normalize email early so all downstream checks use the canonical form.
	if req.Email != "" {
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	}
	// The inbox is a passwordless account's only way in.
	if passwordless && req.Email == "" {
		return nil, nil, fmt.Errorf("authsome: signup: email is required")
	}

	// Validate password. A passwordless sign-up has none to check.
	policy := e.passwordPolicy()
	if !passwordless {
		if err := policy.ValidatePassword(req.Password); err != nil {
			return nil, nil, err
		}

		// Breach check. It fails open, and says so: a lookup that could not run
		// is counted as a control that did not run.
		if policy.CheckBreached && e.passwordBreached(ctx, req.AppID.String(), req.Password) {
			return nil, nil, account.ErrPasswordBreached
		}
	}

	// Plugin: before signup
	if err := e.plugins.EmitBeforeSignUp(ctx, req); err != nil {
		if passwordless {
			return nil, nil, fmt.Errorf("authsome: before signup: %w: %w", account.ErrSignUpRefused, err)
		}
		return nil, nil, fmt.Errorf("authsome: before signup: %w", err)
	}

	// Validate custom form fields against the active form config (if any).
	if len(req.Metadata) > 0 {
		fc, err := e.store.GetFormConfig(ctx, req.AppID, formconfig.FormTypeSignup)
		if err == nil && fc != nil && fc.Active {
			if errs := formconfig.ValidateSubmission(fc.Fields, req.Metadata); len(errs) > 0 {
				// Return the first validation error.
				for _, msg := range errs {
					return nil, nil, fmt.Errorf("authsome: form validation: %s", msg)
				}
			}
		}
	}

	// Check email uniqueness across all accounts' emails (incl. secondaries).
	_, err := e.store.GetUserByAnyEmail(ctx, req.AppID, id.Nil, req.Email)
	if err == nil {
		return nil, nil, account.ErrEmailTaken
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, nil, fmt.Errorf("authsome: check email: %w", err)
	}
	if aliasErr := e.checkEmailAlias(ctx, req.AppID, req.Email); aliasErr != nil {
		return nil, nil, aliasErr
	}

	// Check username uniqueness (if provided)
	if req.Username != "" {
		// id.Nil on purpose: a handle is claimed across the whole app, the
		// same way the email check above is app-wide, even though storage
		// only enforces uniqueness per environment.
		_, lookupErr := e.store.GetUserByUsername(ctx, req.AppID, id.Nil, req.Username)
		if lookupErr == nil {
			return nil, nil, account.ErrUsernameTaken
		}
		if !errors.Is(lookupErr, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("authsome: check username: %w", lookupErr)
		}
	}

	// Resolve default environment when not explicitly provided.
	if req.EnvID.IsNil() {
		if env, _ := e.GetDefaultEnvironment(ctx, req.AppID); env != nil { //nolint:errcheck // best-effort env lookup
			req.EnvID = env.ID
		}
	}

	// Hash password using configured algorithm. A passwordless account
	// keeps an empty hash, which no password ever matches.
	var hash string
	if !passwordless {
		hash, err = e.hashPassword(ctx, req.Password, policy)
		if err != nil {
			return nil, nil, err
		}
	}

	// Create user
	u := account.NewUser(req, hash)

	// Plugin: before user create
	if hookErr := e.plugins.EmitBeforeUserCreate(ctx, u); hookErr != nil {
		return nil, nil, fmt.Errorf("authsome: before user create: %w", hookErr)
	}

	// Seed the user together with its primary email row so the address is
	// recorded in authsome_user_emails — this lets social/SSO sign-ins later
	// link to this account by email and enforces cross-account email
	// uniqueness (incl. against other accounts' secondary emails).
	emailSource := "password"
	if passwordless {
		emailSource = "passwordless"
	}
	if createErr := e.store.CreateUserWithPrimaryEmail(ctx, u, user.NewPrimaryEmail(u, emailSource)); createErr != nil {
		return nil, nil, fmt.Errorf("authsome: create user: %w", createErr)
	}

	// Plugin: after user create
	e.plugins.EmitAfterUserCreate(ctx, u)

	// Issue an email-verification OTP for the new (unverified) user. Best-effort:
	// a failure to mint/deliver the code must not block signup. A passwordless
	// sign-up skips it: the caller's own link or code proves the inbox.
	if !u.EmailVerified && !passwordless {
		if _, issueErr := e.issueEmailVerificationForUser(ctx, u); issueErr != nil {
			e.logger.Warn("authsome: issue email verification failed", log.String("error", issueErr.Error()))
		}
	}

	// Assign default Warden role to the new user. Platform ownership is not
	// granted here: an unverified sign-up must never hold it. The claim
	// happens in promoteVerifiedOwner once the email is proven.
	e.EnsureDefaultRole(ctx, req.AppID, u.ID)

	// An account whose email has to be verified first gets no session: the
	// verification code is its way in. A session here would let it into
	// the app from any other tab while the UI still asked for the code.
	var sess *session.Session
	if !passwordless && (u.EmailVerified || !e.EmailVerificationRequired(ctx, req.AppID)) {
		// Create session (using per-app + per-env config; JWT if configured)
		sess, err = e.newSession(req.AppID, u.ID, req.EnvID, e.sessionConfigForApp(ctx, req.AppID, req.EnvID), req.DPoPJKT)
		if err != nil {
			return nil, nil, fmt.Errorf("authsome: create session token: %w", err)
		}

		// Bind session to device (registers or finds device via fingerprint upsert)
		e.bindSessionToDevice(ctx, sess, req.AppID, req.EnvID, req.IPAddress, req.UserAgent)

		// Plugin: before session create
		if hookErr := e.plugins.EmitBeforeSessionCreate(ctx, sess); hookErr != nil {
			return nil, nil, fmt.Errorf("authsome: before session create: %w", hookErr)
		}

		if storeErr := e.store.CreateSession(ctx, sess); storeErr != nil {
			return nil, nil, fmt.Errorf("authsome: create session: %w", storeErr)
		}
		e.plugins.EmitAfterSessionCreate(ctx, sess)
	}

	// Plugin: after signup. sess is nil while the email awaits verification.
	e.plugins.EmitAfterSignUp(ctx, u, sess)

	// Global hook bus (which is also the audit trail)
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionSignUp,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     req.AppID.String(),
		Category:   "auth",
	})

	// Relay
	e.relayEvent(ctx, "user.created", req.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
		"email":   u.Email,
	})

	return u, sess, nil
}

// SignIn authenticates a user and returns the user + session.
func (e *Engine) SignIn(ctx context.Context, req *account.SignInRequest) (_ *user.User, _ *session.Session, signInErr error) {
	if err := e.requireStarted(); err != nil {
		return nil, nil, err
	}

	// The attempt is counted once. IssueSession counts it from the moment
	// it is reached; a refusal before that is counted here on the way out.
	// lookupFailed separates a store that could not answer from an
	// identifier nobody holds, which is only ever "invalid".
	issuing, lookupFailed := false, false
	defer func() {
		if issuing {
			return
		}
		result := signInResult(signInErr)
		if lookupFailed {
			result = telemetry.SignInError
		}
		e.tel.SignIn(telemetry.MethodPassword, result)
	}()

	// Build lockout key from identifier + appID
	lockoutKey := e.lockoutKey(req)

	// Per-identifier budget: a distributed guess against one account is
	// refused here even though every request arrives from a fresh address.
	if err := e.AllowIdentifier(ctx, "signin", req.AppID, firstNonEmpty(req.Email, req.Username), e.config.RateLimit.SignInLimit); err != nil {
		return nil, nil, err
	}

	// Check account lockout before proceeding
	if e.lockout != nil {
		locked, until, err := e.lockout.IsLocked(ctx, lockoutKey)
		if err != nil {
			e.logger.Warn("authsome: lockout check failed", log.String("error", err.Error()))
		}
		if locked {
			e.count("auth.lockout", req.AppID.String())
			e.hooks.Emit(ctx, &hook.Event{
				Action:   hook.ActionSignIn,
				Resource: hook.ResourceSession,
				Tenant:   req.AppID.String(),
				Err:      account.ErrAccountLocked,
				Severity: hook.SeverityWarning,
				Category: "auth",
				Reason:   "account_locked",
				Metadata: map[string]string{
					"identifier_hash": hashIdentifier(firstNonEmpty(req.Email, req.Username)),
					"locked_until":    until.Format(time.RFC3339),
				},
			})
			return nil, nil, &account.LockedError{Until: until}
		}
	}

	// Plugin: before signin
	if err := e.plugins.EmitBeforeSignIn(ctx, req); err != nil {
		return nil, nil, &hookRefusedError{fmt.Errorf("authsome: before signin: %w", err)}
	}

	// Normalize email for case-insensitive lookup (emails are stored lowercase).
	if req.Email != "" {
		req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	}

	// Resolve the environment before the lookup, not after. Sign-in must
	// resolve the credential inside the environment the session will belong
	// to, or a staging request could authenticate a production account that
	// happens to share an address or handle.
	if req.EnvID.IsNil() {
		if env, _ := e.GetDefaultEnvironment(ctx, req.AppID); env != nil { //nolint:errcheck // best-effort env lookup
			req.EnvID = env.ID
		}
	}

	// Lookup user
	var u *user.User
	var err error
	switch {
	case req.Email != "":
		u, err = e.store.GetUserByEmail(ctx, req.AppID, req.EnvID, req.Email)
	case req.Username != "":
		u, err = e.store.GetUserByUsername(ctx, req.AppID, req.EnvID, req.Username)
	default:
		return nil, nil, account.ErrInvalidCredentials
	}

	if err != nil {
		// An unknown identifier pays the same hash a known one would, so
		// the response time does not say which identifiers exist. It gets
		// the same verify password span too, so a trace doesn't either.
		lookupFailed = !errors.Is(err, store.ErrNotFound)
		e.consumeDummyVerify(ctx, req.Password)
		e.recordFailedSignin(ctx, req, lockoutKey)
		return nil, nil, account.ErrInvalidCredentials
	}

	// An account created without a password (a passwordless sign-up) has
	// no hash, and no password, empty or not, signs it in. It pays the same
	// hash an unknown identifier does so the response time doesn't say
	// which accounts have a password. Forgot and reset password set one.
	if u.PasswordHash == "" {
		e.consumeDummyVerify(ctx, req.Password)
		e.recordFailedSignin(ctx, req, lockoutKey)
		return nil, nil, account.ErrInvalidCredentials
	}

	// Verify the password before the ban: a wrong password on a banned
	// account gets the generic answer, so probing a ban costs the right
	// password.
	if checkErr := e.verifyPassword(ctx, u.PasswordHash, req.Password); checkErr != nil {
		e.recordFailedSignin(ctx, req, lockoutKey)
		return nil, nil, account.ErrInvalidCredentials
	}

	// Check banned
	if u.IsBanned(time.Now()) {
		e.recordFailedSignin(ctx, req, lockoutKey)
		return nil, nil, account.ErrUserBanned
	}

	// Reset lockout on successful authentication
	if e.lockout != nil {
		_ = e.lockout.Reset(ctx, lockoutKey) //nolint:errcheck // best-effort reset
	}

	// Users whose email is not verified are blocked from signing in unless
	// enforcement is off. IssueSession refuses them too; checking here first
	// returns the user, so the caller can send them to verify.
	if !u.EmailVerified && e.EmailVerificationRequired(ctx, req.AppID) {
		return u, nil, account.ErrEmailNotVerified
	}

	// MFARequired enforcement is now handled inside Engine.IssueSession
	// (the centralized chokepoint every login path goes through). The
	// previous inline check here was a transitional safety net; with
	// SignIn delegating session minting to IssueSession below, the gate
	// fires there and we don't need a duplicate here.

	// Check password expiration
	if e.config.Password.MaxAgeDays > 0 && u.PasswordChangedAt != nil {
		maxAge := time.Duration(e.config.Password.MaxAgeDays) * 24 * time.Hour
		if time.Since(*u.PasswordChangedAt) > maxAge {
			// Reset lockout so the user can change their password
			if e.lockout != nil {
				_ = e.lockout.Reset(ctx, lockoutKey) //nolint:errcheck // best-effort reset
			}
			return u, nil, account.ErrPasswordExpired
		}
	}

	// Transparent rehash if the password algorithm has changed (e.g. bcrypt→argon2id).
	policy := e.passwordPolicy()
	if account.NeedsRehash(u.PasswordHash, policy) {
		if newHash, hashErr := e.hashPassword(ctx, req.Password, policy); hashErr == nil {
			u.PasswordHash = newHash
			u.UpdatedAt = time.Now()
			if updateErr := e.store.UpdateUser(ctx, u); updateErr != nil {
				e.logger.Warn("authsome: rehash on login failed", log.String("error", updateErr.Error()))
			}
		}
	}

	// Delegate session minting to IssueSession — the centralized
	// chokepoint that enforces MFARequired and emits session-create
	// hooks/audit. SignIn keeps the signin-specific telemetry below
	// (after-signin plugin hook, signin audit) since those describe
	// the auth event rather than the session itself.
	issuing = true
	result, err := e.IssueSession(ctx, &IssueSessionRequest{
		User:       u,
		AppID:      req.AppID,
		EnvID:      req.EnvID,
		AuthMethod: "password",
		IPAddress:  req.IPAddress,
		UserAgent:  req.UserAgent,
		DPoPJKT:    req.DPoPJKT,

		TrustedDeviceToken: req.TrustedDeviceToken,
	})
	if err != nil {
		return u, nil, err
	}
	sess := result.Session

	// Plugin: after signin (signin-specific; IssueSession already
	// fired BeforeSessionCreate/AfterSessionCreate).
	e.plugins.EmitAfterSignIn(ctx, u, sess)

	// IssueSession already recorded ActionSignIn with the auth method, so the
	// trail holds exactly one sign-in event per session.

	// Relay
	e.relayEvent(ctx, "auth.signin", req.AppID.String(), map[string]string{
		"user_id":    u.ID.String(),
		"session_id": sess.ID.String(),
	})

	return u, sess, nil
}

// SignOut terminates a session.
func (e *Engine) SignOut(ctx context.Context, sessionID id.SessionID) error {
	if err := e.requireStarted(); err != nil {
		return err
	}

	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("authsome: get session: %w", err)
	}

	// Plugin: before signout
	if hookErr := e.plugins.EmitBeforeSignOut(ctx, sessionID); hookErr != nil {
		return fmt.Errorf("authsome: before signout: %w", hookErr)
	}

	if deleteErr := e.store.DeleteSession(ctx, sessionID); deleteErr != nil {
		return fmt.Errorf("authsome: delete session: %w", deleteErr)
	}

	// Plugin: after signout
	e.plugins.EmitAfterSignOut(ctx, sessionID)
	e.plugins.EmitAfterSessionRevoke(ctx, sessionID)

	// Global hook bus (which is also the audit trail)
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionSignOut,
		Resource:   hook.ResourceSession,
		ResourceID: sessionID.String(),
		ActorID:    sess.UserID.String(),
		Tenant:     sess.AppID.String(),
		Category:   "auth",
	})

	// Relay
	e.relayEvent(ctx, "auth.signout", sess.AppID.String(), map[string]string{
		"user_id":    sess.UserID.String(),
		"session_id": sessionID.String(),
	})

	return nil
}

// RefreshOpts carries optional client context for binding validation during refresh.
type RefreshOpts struct {
	// IPAddress is the client IP to validate against the session's stored IP.
	IPAddress string
	// UserAgent is the client User-Agent to validate against the session's stored UA.
	UserAgent string

	// DPoPProof is the raw DPoP header from the refresh request. Required when
	// the session being refreshed is bound; ignored when it is not.
	DPoPProof string
	// Method and RequestURL describe the refresh request, for htm and htu.
	Method     string
	RequestURL string

	// KeepRefreshToken rotates only the access token. Auto-refresh sets it
	// when the refresh token is not exposed to the client: rotating a token
	// the client will never receive would strand the one it holds, and its
	// next explicit refresh would read as a replay.
	KeepRefreshToken bool
}

// Refresh generates new tokens for an existing session using the refresh token.
// When RefreshOpts are provided and session binding is enabled, the client IP
// and/or User-Agent are validated against the session's stored values.
//
// Replay detection (RFC 6819 §5.2.2.3): every successful rotation records
// the OLD refresh-token hash as revoked. If a previously-rotated token is
// presented again, the entire session family is revoked, an audit event is
// recorded, and a generic ErrInvalidCredentials is returned (the caller must
// not learn that replay was the reason).
// refuseReplayedRefresh is the replay check shared by every refresh path:
// a presented hash that is already in the revoked set is either a leaked
// token being replayed or a double spend, so the whole family is revoked
// and the caller refused.
func (e *Engine) refuseReplayedRefresh(ctx context.Context, presentedHash string, opts ...RefreshOpts) (replayErr error) {
	// Replay check: if the presented token's hash is already in the
	// revoked set, this is either a leaked token being replayed or a
	// double-spend. Either way: cascade-revoke the family and refuse.
	//
	// The cascade + security alert fire only the FIRST time a given token
	// transitions to replay_detected (MarkRefreshTokenReplayed is an atomic
	// conditional upgrade). A client stuck re-presenting an already-dead token
	// — the common cause of a runaway audit stream — is refused quietly on
	// every subsequent attempt without re-alerting or re-revoking.
	if revoked, _ := e.store.IsRefreshTokenRevoked(ctx, presentedHash); revoked { //nolint:errcheck // err treated as "not revoked"
		firstReplay, mrErr := e.store.MarkRefreshTokenReplayed(ctx, presentedHash)
		if mrErr != nil {
			e.logger.Warn("authsome: mark refresh-token replayed failed",
				log.String("error", mrErr.Error()),
			)
		}
		if !firstReplay {
			// Already handled — refuse without re-alerting to avoid a storm.
			return account.ErrInvalidCredentials
		}
		e.count("refresh.replay_detected", "")
		// The caller still gets the bare sentinel (finishRefresh unwraps
		// this); only the refresh counter learns it was a replay.
		defer func() { replayErr = &refreshRefusalError{telemetry.RefreshReplayDetected, replayErr} }()

		var ipAddr, userAgent string
		if len(opts) > 0 {
			ipAddr = opts[0].IPAddress
			userAgent = opts[0].UserAgent
		}
		familyID, ferr := e.store.GetRevokedRefreshTokenFamily(ctx, presentedHash)
		if ferr == nil && !familyID.IsNil() {
			if rerr := e.store.RevokeRefreshTokenFamily(ctx, familyID, session.RevokeReasonReplayDetected); rerr != nil {
				e.logger.Warn("authsome: revoke refresh-token family failed",
					log.String("family_id", familyID.String()),
					log.String("error", rerr.Error()),
				)
			}
		}
		md := map[string]string{
			"family_id":  familyID.String(),
			"ip":         ipAddr,
			"user_agent": userAgent,
		}
		e.hooks.Emit(ctx, &hook.Event{
			Action:   hook.ActionRefreshTokenReplayed,
			Resource: hook.ResourceSession,
			Severity: hook.SeverityWarning,
			Outcome:  hook.OutcomeFailure,
			Category: "auth",
			Metadata: md,
		})
		return account.ErrInvalidCredentials
	}

	return nil
}

func (e *Engine) Refresh(ctx context.Context, refreshToken string, opts ...RefreshOpts) (*session.Session, error) {
	ctx, finish := e.startRefresh(ctx, telemetry.RefreshViaRefreshToken)
	sess, err := e.refresh(ctx, refreshToken, opts...)
	return sess, finish(err)
}

func (e *Engine) refresh(ctx context.Context, refreshToken string, opts ...RefreshOpts) (*session.Session, error) {
	if err := e.refuseReplayedRefresh(ctx, store.HashToken(refreshToken), opts...); err != nil {
		return nil, err
	}

	sess, err := e.store.GetSessionByRefreshToken(ctx, refreshToken)
	if err != nil {
		return nil, account.ErrInvalidCredentials
	}
	// A refresh token issued to an OAuth2 client is redeemed at the token
	// endpoint with client authentication, never at the session refresh
	// route where anyone holding it could rotate it.
	if sess.ClientID != "" {
		return nil, account.ErrInvalidCredentials
	}
	return e.rotateSession(ctx, sess, opts...)
}

// RefreshForClient rotates a session the OAuth2 provider issued to clientID.
// It is the engine half of the token endpoint's refresh_token grant: the
// caller has authenticated the client already; here the token is checked
// for replay, matched to that client, and rotated with the same refusals as
// any refresh, including the DPoP proof check for a bound session.
func (e *Engine) RefreshForClient(ctx context.Context, refreshToken, clientID string, opts ...RefreshOpts) (*session.Session, error) {
	ctx, finish := e.startRefresh(ctx, telemetry.RefreshViaClient)
	sess, err := e.refreshForClient(ctx, refreshToken, clientID, opts...)
	return sess, finish(err)
}

func (e *Engine) refreshForClient(ctx context.Context, refreshToken, clientID string, opts ...RefreshOpts) (*session.Session, error) {
	if clientID == "" {
		return nil, account.ErrInvalidCredentials
	}
	if err := e.refuseReplayedRefresh(ctx, store.HashToken(refreshToken), opts...); err != nil {
		return nil, err
	}
	sess, err := e.store.GetSessionByRefreshToken(ctx, refreshToken)
	if err != nil {
		return nil, account.ErrInvalidCredentials
	}
	if sess.ClientID != clientID {
		return nil, account.ErrInvalidCredentials
	}
	return e.rotateSession(ctx, sess, opts...)
}

// RefreshBySessionToken rotates the session behind an access token the caller
// already holds, without the caller presenting the refresh token.
//
// This is the cookie path: a browser that authenticated with the session
// cookie has proven it holds the current access token, and the store keeps
// the refresh token only as a hash, so there is no plaintext to hand back
// and feed into Refresh. Everything Refresh enforces after the lookup applies
// here too: bans, agent sessions, expiry, the absolute lifetime, binding and
// DPoP. A session issued without a refresh token cannot be rotated this way.
func (e *Engine) RefreshBySessionToken(ctx context.Context, sessionToken string, opts ...RefreshOpts) (*session.Session, error) {
	ctx, finish := e.startRefresh(ctx, telemetry.RefreshViaSessionToken)
	sess, err := e.refreshBySessionToken(ctx, sessionToken, opts...)
	return sess, finish(err)
}

func (e *Engine) refreshBySessionToken(ctx context.Context, sessionToken string, opts ...RefreshOpts) (*session.Session, error) {
	sess, err := e.store.GetSessionByToken(ctx, sessionToken)
	if err != nil {
		return nil, account.ErrInvalidCredentials
	}
	if sess.RefreshTokenHash == "" {
		return nil, account.ErrInvalidCredentials
	}
	return e.rotateSession(ctx, sess, opts...)
}

// RefreshBySessionID rotates the session with the given id into fresh tokens
// without the caller presenting either of its credentials.
//
// This exists for hand-offs that already proved who is asking by other
// means: the SSO one-time code, which the browser redeems after the identity
// provider delivered it, names the session it stands for and nothing more.
// The store keeps only hashes, so the tokens minted at callback time cannot
// be read back; rotating the session gives the redeemer live tokens and
// retires the ones nobody ever received. Everything Refresh enforces after
// the lookup applies here too.
func (e *Engine) RefreshBySessionID(ctx context.Context, sessionID id.SessionID, opts ...RefreshOpts) (*session.Session, error) {
	ctx, finish := e.startRefresh(ctx, telemetry.RefreshViaSessionID)
	sess, err := e.refreshBySessionID(ctx, sessionID, opts...)
	return sess, finish(err)
}

func (e *Engine) refreshBySessionID(ctx context.Context, sessionID id.SessionID, opts ...RefreshOpts) (*session.Session, error) {
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, account.ErrInvalidCredentials
	}
	if sess.RefreshTokenHash == "" {
		return nil, account.ErrInvalidCredentials
	}
	return e.rotateSession(ctx, sess, opts...)
}

// rotateSession is the half of Refresh that runs after the session is in
// hand: every refusal, the token mint, the compare-and-swap and the
// revocation of the refresh token that was just spent. sess must have come
// from the store, so it carries TokenHash and RefreshTokenHash.
func (e *Engine) rotateSession(ctx context.Context, sess *session.Session, opts ...RefreshOpts) (*session.Session, error) {
	// The refresh token being spent is revoked by hash once the rotation
	// commits; capture it before RefreshSession and RotateSession replace
	// the hashes on sess with the new ones.
	spentRefreshHash := sess.RefreshTokenHash

	// Refuse to rotate an agent-principal session. This generic path has no
	// grant to consult: account.RefreshSession sets ExpiresAt to now plus the
	// app's configured TokenTTL with no awareness that an agent session's
	// lifetime is supposed to be bounded by an agentauth.AgentGrant, so a
	// rotation here would let an agent session outlive a revoked or expired
	// grant indefinitely — the "never outlives the grant" invariant
	// IssueAgentSession clamps at mint time is otherwise undone by the first
	// refresh. Reaching into agentauth's grant store from here to clamp and
	// re-validate properly would mean this engine package importing a
	// specific plugin's package, which is the dependency direction the
	// plugin architecture exists to avoid: the engine does not know about
	// individual plugins by type. Refusing outright is the safe default
	// until a proper seam for agent-aware refresh exists (see
	// plugins/agentauth/doc.go, point 5, for the current re-issue-don't-refresh
	// contract this enforces); a refused refresh costs the caller a re-authentication,
	// an unclamped one costs the grant model its only enforcement point on
	// this path.
	if sess.PrincipalKind == session.PrincipalKindAgent {
		return nil, account.ErrInvalidCredentials
	}

	// A banned user must not be able to trade a refresh token for a fresh
	// access token: the ban is checked here, not only at sign-in.
	if sess.IsHumanPrincipal() {
		u, userErr := e.store.GetUser(ctx, sess.UserID)
		if userErr != nil {
			return nil, account.ErrInvalidCredentials
		}
		if u.IsBanned(time.Now()) {
			return nil, account.ErrUserBanned
		}
	}

	// A refresh hands the admin a new session as the target, so it is held to
	// the ceiling Impersonate applies. The target may have gained a role since,
	// the admin may have lost one, or the session may predate the ceiling. The
	// access token still in circulation is no better, so the session ends.
	if sess.ActorGrant == principal.GrantImpersonation {
		may, mayErr := e.MayActAs(ctx, sess.AppID, sess.ImpersonatedBy(), sess.UserID)
		if mayErr != nil {
			return nil, fmt.Errorf("authsome: refresh session: compare roles: %w", mayErr)
		}
		if !may {
			_ = e.store.DeleteSession(ctx, sess.ID) //nolint:errcheck // best-effort cleanup
			return nil, account.ErrInvalidCredentials
		}
	}

	// Capture the pre-rotation access token hash. The rotation below is
	// committed via a compare-and-swap keyed on this value, so two concurrent
	// refreshes presenting the same token cannot both persist their
	// (different) rotated tokens: exactly one wins. The store hands back the
	// hash, never the plaintext, for a session found by its refresh token.
	oldAccessTokenHash := sess.TokenHash

	// Check if refresh token is expired
	if time.Now().After(sess.RefreshTokenExpiresAt) {
		_ = e.store.DeleteSession(ctx, sess.ID) //nolint:errcheck // best-effort cleanup
		return nil, account.ErrSessionExpired
	}
	// A refresh cannot carry a session past its absolute lifetime.
	absoluteLifetime := e.AbsoluteLifetimeFor(ctx, sess.AppID)
	if sess.PastAbsoluteDeadline(absoluteLifetime, time.Now()) {
		_ = e.store.DeleteSession(ctx, sess.ID) //nolint:errcheck // best-effort cleanup
		return nil, account.ErrSessionExpired
	}

	// Session binding: validate client IP and/or device match during refresh.
	if len(opts) > 0 {
		o := opts[0]
		mgr := e.Settings()
		if mgr != nil {
			resolveOpts := settings.ResolveOpts{}
			if sess.AppID.Prefix() != "" {
				resolveOpts.AppID = sess.AppID.String()
			}

			bindIP, _ := settings.Get(ctx, mgr, SettingBindToIP, resolveOpts)         //nolint:errcheck // best-effort
			bindDevice, _ := settings.Get(ctx, mgr, SettingBindToDevice, resolveOpts) //nolint:errcheck // best-effort

			if bindIP && sess.IPAddress != "" && o.IPAddress != "" && o.IPAddress != sess.IPAddress {
				return nil, account.ErrInvalidCredentials
			}
			if bindDevice && sess.UserAgent != "" && o.UserAgent != "" && o.UserAgent != sess.UserAgent {
				return nil, account.ErrInvalidCredentials
			}
		}
	}

	// DPoP: a bound session may only be refreshed by the key it is bound to,
	// and the rotated session keeps that binding.
	//
	// Both halves matter. Skipping the check lets a stolen refresh token be
	// redeemed by anyone; skipping the inheritance lets it be redeemed once
	// and traded for an unbound access token, which is the same outcome one
	// rotation later.
	if sess.DPoPJKT != "" {
		o := RefreshOpts{}
		if len(opts) > 0 {
			o = opts[0]
		}
		if dpopErr := e.verifyRefreshDPoP(ctx, sess, o); dpopErr != nil {
			return nil, &refreshRefusalError{telemetry.RefreshDPoPRejected, account.ErrInvalidCredentials}
		}
	}

	// A refresh copies the session's active org into the new token, so the
	// membership behind it is checked again first. Removing a member clears
	// the org on their sessions, but only best-effort, and a refresh that read
	// the row before the clear writes the whole row back on rotation, org
	// included. Without this check every later refresh in the chain would
	// re-sign org_id for an org the user has left. The drop is persisted by
	// the rotation below. With no organization plugin registered nothing can
	// vouch for the org, so it is dropped too.
	if !sess.OrgID.IsNil() {
		member, memberErr := e.isOrgMember(ctx, sess.UserID, sess.OrgID)
		if memberErr != nil && !errors.Is(memberErr, errOrgPluginMissing) {
			return nil, fmt.Errorf("authsome: refresh session: check org membership: %w", memberErr)
		}
		if !member {
			e.logger.Info("authsome: refresh dropped an org the user no longer belongs to",
				log.String("session_id", sess.ID.String()),
				log.String("org_id", sess.OrgID.String()),
			)
			sess.OrgID = id.OrgID{}
		}
	}

	// Lazily backfill FamilyID for legacy sessions that pre-date Phase 3E.2.
	// Without a family, replay-cascade can't link siblings — but a single
	// session is still safer than refusing every legacy refresh.
	if sess.FamilyID.IsNil() {
		sess.FamilyID = id.NewSessionFamilyID()
	}
	familyID := sess.FamilyID

	// Generate new tokens (using per-app + per-env config if available).
	// account.RefreshSession mutates sess in place; the new RefreshToken
	// inherits the same FamilyID by virtue of leaving the field untouched.
	cfg := e.sessionConfigForApp(ctx, sess.AppID, sess.EnvID)
	if len(opts) > 0 && opts[0].KeepRefreshToken {
		cfg.RotateRefreshToken = false
	}
	if err := account.RefreshSession(sess, cfg); err != nil {
		return nil, fmt.Errorf("authsome: refresh session: %w", err)
	}
	// The rotated tokens stop at the absolute deadline too.
	sess.ClampToAbsoluteDeadline(absoluteLifetime)

	// account.RefreshSession always mints an opaque access token. If the app is
	// configured for JWT access tokens, re-derive a JWT here (mirroring
	// newSession) so a refresh does not silently downgrade the token format,
	// which would break stateless verification and JWT-revocation binding.
	//
	// Unless the session carries an actor chain. A chain-carrying session must
	// never be handed a credential that drops the chain: the middleware
	// reconstructs the chain from the session row, and a JWT is validated
	// statelessly and loads no row at all. The row would keep its actors while
	// the credential stopped carrying anyone to them.
	//
	// Without this guard the escalation closed at mint time reopens one door
	// along. ExchangeToken and Impersonate both mint opaque tokens
	// (see newOpaqueSession), but a refresh re-derived a JWT regardless, and
	// /v1/admin/impersonate returns the refresh token in its body. So an
	// impersonating admin on a JWT app could refresh into a JWT, present it to
	// /token/exchange, and have middleware.SessionFrom find nothing:
	// CallerActors arrives empty and the chained-exchange refusal never fires.
	//
	// The format downgrade this accepts is the lesser harm, and it is not
	// really a downgrade: the token was already opaque when the session was
	// minted, so a client holding it never had a JWT to lose.
	tokFmt := e.TokenFormatForApp(sess.AppID.String())
	if tokFmt.Name() == "jwt" && len(sess.Actors) == 0 {
		jwtToken, genErr := tokFmt.GenerateAccessToken(accessTokenClaims(sess, sess.UpdatedAt))
		if genErr != nil {
			return nil, fmt.Errorf("authsome: refresh session: regenerate jwt: %w", genErr)
		}
		sess.Token = jwtToken
	}

	rotated, err := e.store.RotateSession(ctx, sess, oldAccessTokenHash)
	if err != nil {
		// The session can be concurrently deleted out from under us when a
		// sibling refresh detects replay and revokes the whole family. That is
		// a benign lost race for this caller — not a server error — so refuse
		// cleanly rather than surfacing a 500.
		if errors.Is(err, store.ErrNotFound) {
			return nil, account.ErrInvalidCredentials
		}
		return nil, fmt.Errorf("authsome: update session: %w", err)
	}
	if !rotated {
		// A concurrent refresh already rotated this session between our fetch
		// and write. Refuse this request rather than returning tokens that were
		// never persisted (which would silently sign the client out on its next
		// call). This is a benign race, not a token replay, so we deliberately
		// do NOT flag the family — avoiding a revocation storm on legitimate
		// concurrent refreshes (e.g. a page firing several XHRs near expiry).
		return nil, account.ErrInvalidCredentials
	}

	// Record the OLD refresh-token hash as rotated. A subsequent Refresh
	// call presenting this same token will trigger the replay branch above.
	if cfg.RotateRefreshToken {
		if mErr := e.store.MarkRefreshTokenRevoked(ctx, spentRefreshHash, familyID, session.RevokeReasonRotated); mErr != nil {
			e.logger.Warn("authsome: mark refresh-token revoked failed",
				log.String("family_id", familyID.String()),
				log.String("error", mErr.Error()),
			)
		}
	}

	// Plugin: after session refresh
	e.plugins.EmitAfterSessionRefresh(ctx, sess)

	// Global hook bus
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRefresh,
		Resource:   hook.ResourceSession,
		ResourceID: sess.ID.String(),
		ActorID:    sess.UserID.String(),
		Tenant:     sess.AppID.String(),
	})

	return sess, nil
}

// verifyRefreshDPoP checks that a refresh of a bound session carries a proof
// for the key it is bound to.
//
// A wrong-key proof gets its own audit action. A changed IP has innocent
// explanations, a mobile network hand-off among them; a structurally valid
// proof signed by a different key does not, so it should not sit in the same
// bucket as ordinary client breakage.
func (e *Engine) verifyRefreshDPoP(ctx context.Context, sess *session.Session, o RefreshOpts) error {
	if o.DPoPProof == "" {
		return dpop.ErrMalformedProof
	}

	proof, err := dpop.Parse(o.DPoPProof)
	if err != nil {
		return err
	}

	err = e.DPoPValidator().Validate(ctx, proof, dpop.Expectation{
		Method:      o.Method,
		URL:         o.RequestURL,
		ExpectedJKT: sess.DPoPJKT,
	})
	if err == nil {
		return nil
	}

	if errors.Is(err, dpop.ErrKeyMismatch) {
		md := map[string]string{
			"session_id": sess.ID.String(),
			"bound_jkt":  sess.DPoPJKT,
			"proof_jkt":  proof.JKT,
			"ip":         o.IPAddress,
		}
		e.hooks.Emit(ctx, &hook.Event{
			Action:     hook.ActionDPoPKeyMismatch,
			Resource:   hook.ResourceSession,
			ResourceID: sess.ID.String(),
			ActorID:    sess.UserID.String(),
			Tenant:     sess.AppID.String(),
			Severity:   hook.SeverityWarning,
			Outcome:    hook.OutcomeFailure,
			Category:   "auth",
			Metadata:   md,
		})
	}
	return err
}

// GetMe returns the current user by ID.
func (e *Engine) GetMe(ctx context.Context, userID id.UserID) (*user.User, error) {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: get user: %w", err)
	}
	return u, nil
}

// UpdateMe updates the current user.
func (e *Engine) UpdateMe(ctx context.Context, u *user.User) error {
	if err := e.plugins.EmitBeforeUserUpdate(ctx, u); err != nil {
		return fmt.Errorf("authsome: before user update: %w", err)
	}

	u.UpdatedAt = time.Now()
	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: update user: %w", err)
	}

	e.plugins.EmitAfterUserUpdate(ctx, u)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionUserUpdate,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     u.AppID.String(),
		Metadata: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "user.updated", u.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})

	return nil
}

// ListSessions returns all sessions for a user.
func (e *Engine) ListSessions(ctx context.Context, userID id.UserID) ([]*session.Session, error) {
	return e.store.ListUserSessions(ctx, userID)
}

// ListSessionsPage is the bounded twin of ListSessions for the request path.
func (e *Engine) ListSessionsPage(ctx context.Context, userID id.UserID, opts page.Opts) (page.Page[*session.Session], error) {
	return e.store.ListUserSessionsPage(ctx, userID, opts)
}

// ListAllSessions returns the most recent sessions across all users, up to limit.
func (e *Engine) ListAllSessions(ctx context.Context, limit int) ([]*session.Session, error) {
	return e.store.ListSessions(ctx, limit)
}

// foreignRowScan is how many rows across every app the engine reads to answer
// for one app when the store has no app-scoped list.
const foreignRowScan = 10000

// ListAppSessions returns the app's most recent sessions, up to limit.
func (e *Engine) ListAppSessions(ctx context.Context, appID id.AppID, limit int) ([]*session.Session, error) {
	if lister, ok := UnwrapStore(e.store).(session.AppLister); ok {
		return lister.ListAppSessions(ctx, appID, limit)
	}
	all, err := e.store.ListSessions(ctx, foreignRowScan)
	if err != nil {
		return nil, err
	}
	return firstOfApp(all, appID, limit, func(s *session.Session) id.AppID { return s.AppID }), nil
}

// firstOfApp returns the first limit rows that belong to appID.
func firstOfApp[T any](all []T, appID id.AppID, limit int, appOf func(T) id.AppID) []T {
	out := make([]T, 0)
	for _, row := range all {
		if limit > 0 && len(out) == limit {
			break
		}
		if appOf(row) == appID {
			out = append(out, row)
		}
	}
	return out
}

// RevokeSession deletes a specific session.
func (e *Engine) RevokeSession(ctx context.Context, sessionID id.SessionID) error {
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("authsome: get session: %w", err)
	}

	if err := e.store.DeleteSession(ctx, sessionID); err != nil {
		return fmt.Errorf("authsome: delete session: %w", err)
	}

	e.plugins.EmitAfterSessionRevoke(ctx, sessionID)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionSessionRevoke,
		Resource:   hook.ResourceSession,
		ResourceID: sessionID.String(),
		ActorID:    sess.UserID.String(),
		Tenant:     sess.AppID.String(),
	})

	e.relayEvent(ctx, "session.revoked", sess.AppID.String(), map[string]string{
		"user_id":    sess.UserID.String(),
		"session_id": sessionID.String(),
	})

	return nil
}

// ResolveSessionByToken resolves a session from its token (for middleware).
func (e *Engine) ResolveSessionByToken(ctx context.Context, token string) (*session.Session, error) {
	sess, err := e.store.GetSessionByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if now.After(sess.ExpiresAt) {
		return nil, account.ErrSessionExpired
	}
	// A session that has slid past its absolute lifetime is expired
	// whatever its ExpiresAt says.
	if sess.PastAbsoluteDeadline(e.AbsoluteLifetimeFor(ctx, sess.AppID), now) {
		return nil, account.ErrSessionExpired
	}
	return sess, nil
}

// AbsoluteLifetimeFor resolves session.absolute_lifetime_seconds for an app.
// Zero means no absolute deadline, which only an explicit setting of zero
// produces; the default is thirty days.
func (e *Engine) AbsoluteLifetimeFor(ctx context.Context, appID id.AppID) time.Duration {
	secs := 2592000
	if mgr := e.Settings(); mgr != nil {
		opts := settings.ResolveOpts{}
		if !appID.IsNil() {
			opts.AppID = appID.String()
		}
		if v, err := settings.Get(ctx, mgr, SettingAbsoluteLifetimeSeconds, opts); err == nil {
			secs = v
		}
	}
	if secs < 0 {
		secs = 0
	}
	return time.Duration(secs) * time.Second
}

// ResolveUser resolves a user by ID string (for middleware). A banned user
// does not resolve: every credential path that turns an id into a user runs
// through here, so a ban takes effect on the next request, not the next
// sign-in.
func (e *Engine) ResolveUser(ctx context.Context, userIDStr string) (*user.User, error) {
	userID, err := id.ParseUserID(userIDStr)
	if err != nil {
		return nil, err
	}
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.IsBanned(time.Now()) {
		return nil, account.ErrUserBanned
	}
	return u, nil
}

// ResolvePrincipalByRef adapts Engine.ResolvePrincipal to
// middleware.PrincipalResolver's no-context shape (for middleware).
func (e *Engine) ResolvePrincipalByRef(ctx context.Context, ref principal.Ref) (*principal.Principal, error) {
	return e.ResolvePrincipal(ctx, ref)
}

// ──────────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────────

func (e *Engine) passwordPolicy() account.PasswordPolicy {
	return account.PasswordPolicy{
		MinLength:        e.config.Password.MinLength,
		RequireUppercase: e.config.Password.RequireUppercase,
		RequireLowercase: e.config.Password.RequireLowercase,
		RequireDigit:     e.config.Password.RequireDigit,
		RequireSpecial:   e.config.Password.RequireSpecial,
		BcryptCost:       e.config.Password.BcryptCost,
		Algorithm:        e.config.Password.Algorithm,
		Argon2Params: account.Argon2Params{
			Memory:      e.config.Password.Argon2.Memory,
			Iterations:  e.config.Password.Argon2.Iterations,
			Parallelism: e.config.Password.Argon2.Parallelism,
			SaltLength:  e.config.Password.Argon2.SaltLength,
			KeyLength:   e.config.Password.Argon2.KeyLength,
		},
		CheckBreached: e.config.Password.CheckBreached,
	}
}

func (e *Engine) sessionConfig() account.SessionConfig {
	return account.SessionConfig{
		TokenTTL:           e.config.Session.TokenTTL,
		RefreshTokenTTL:    e.config.Session.RefreshTokenTTL,
		MaxActiveSessions:  e.config.Session.MaxActiveSessions,
		RotateRefreshToken: e.config.Session.ShouldRotateRefreshToken(),
		// Short by default. An exchanged token is meant to be re-minted rather
		// than held, and nothing in the global config surfaces this yet.
		TokenExchangeTTL: 5 * time.Minute,
	}
}

// sessionConfigForApp returns the session config for a specific app, applying
// per-app overrides on top of the global defaults. Resolution order:
//  1. Global engine config (base)
//  2. Per-app session config (stored in DB or seeded from YAML/code)
//  3. Per-environment settings (if envID is provided)
func (e *Engine) sessionConfigForApp(ctx context.Context, appID id.AppID, envIDs ...id.EnvironmentID) account.SessionConfig {
	cfg := e.sessionConfig()

	// Apply per-app overrides.
	if appCfg, err := e.store.GetAppSessionConfig(ctx, appID); err == nil && appCfg != nil {
		appCfg.ApplyTo(&cfg)
	}

	// Apply per-environment overrides (highest priority).
	if len(envIDs) > 0 && !envIDs[0].IsNil() {
		if env, err := e.store.GetEnvironment(ctx, envIDs[0]); err == nil && env.Settings != nil {
			env.Settings.ApplySessionOverrides(&cfg)
		}
	}

	return cfg
}

// newSession creates a new session, optionally generating a JWT access token
// when the app is configured for JWT token format. Falls back to opaque tokens.
//
// dpopJKT is the RFC 9449 thumbprint to bind the session to; empty issues an
// ordinary unbound session. It is threaded into the JWT's cnf claim here
// rather than assigned to sess.DPoPJKT after the token is minted, because a
// JWT-format token validates statelessly from its own claims: setting the
// field on sess afterward would leave the DB row bound while the token
// itself carries no proof-of-possession requirement, silently defeating the
// binding for every JWT-format app.
//
// envID is stamped here for the same reason: the token carries env_id, so the
// environment has to be on the session before the token is signed, not after.
func (e *Engine) newSession(
	appID id.AppID, userID id.UserID, envID id.EnvironmentID, cfg account.SessionConfig, dpopJKT string,
) (*session.Session, error) {
	sess, err := account.NewSession(appID, userID, cfg)
	if err != nil {
		return nil, err
	}
	sess.EnvID = envID
	sess.DPoPJKT = dpopJKT

	// Check if app uses JWT for access tokens.
	tokFmt := e.TokenFormatForApp(appID.String())
	if tokFmt.Name() == "jwt" {
		jwtToken, genErr := tokFmt.GenerateAccessToken(accessTokenClaims(sess, sess.CreatedAt))
		if genErr != nil {
			return nil, genErr
		}
		sess.Token = jwtToken

		// Record on the row whatever audience the token just went out with.
		//
		// The claims above carry none, so GenerateAccessToken falls back to
		// JWTConfig.Audience, and leaving sess.Audience nil made the row and
		// the claim disagree by construction. Both are read by the same
		// audience guard, on the JWT path and the opaque path respectively,
		// and a guard that gets two answers for one credential is not a guard.
		//
		// Nothing changes for a deployment that leaves JWTConfig.Audience
		// unset, which is every deployment that has not opted into an audience.
		if jwtFmt, ok := tokFmt.(*tokenformat.JWT); ok {
			if aud := jwtFmt.ConfiguredAudience(); aud != "" {
				sess.Audience = []string{aud}
			}
		}
	}

	return sess, nil
}

// accessTokenClaims builds the JWT claims for sess's access token, signed at
// issuedAt and expiring with the session's access token. Every engine site
// that signs a token for a session goes through here, so a claim the session
// carries can't be set at one site and forgotten at another. That is how
// org_id and env_id went missing: TokenClaims declared them and no site set
// them.
//
// Each field matters to a consumer that validates the JWT without loading
// the row. Audience keeps a token bound to its resource server. ClientID
// keeps an OAuth2 token parked as the client's rather than the user's own
// login. OrgID and EnvID are what a resource server scopes the request to.
func accessTokenClaims(sess *session.Session, issuedAt time.Time) tokenformat.TokenClaims {
	return tokenformat.TokenClaims{
		UserID:    sess.UserID.String(),
		AppID:     sess.AppID.String(),
		EnvID:     sess.EnvID.String(),
		OrgID:     sess.OrgID.String(),
		SessionID: sess.ID.String(),
		Audience:  sess.Audience,
		Scopes:    sess.Scopes,
		DPoPJKT:   sess.DPoPJKT,
		ClientID:  sess.ClientID,
		IssuedAt:  issuedAt,
		ExpiresAt: sess.ExpiresAt,
	}
}

// newOpaqueSession mints a session whose access token is always the opaque
// random string, even on an app configured to issue JWTs.
//
// This exists for the two paths that put an actor chain on a session: a token
// exchange and an impersonation. A JWT carries no RFC 8693 act claim in this
// codebase (tokenformat.TokenClaims has UserID, AppID, SessionID and the
// scopes, and nothing else), and AuthMiddlewareWithJWT tries JWT validation
// FIRST and returns on success, so a JWT-format credential never causes the
// session row to be loaded. The chain would simply not exist on the request:
// no WithSession, no WithActors, no chain for a guard to narrow against and
// none for the token-exchange endpoint to refuse a second exchange on.
//
// An opaque token has no dots, so tokenformat.IsJWT rejects it and the
// middleware falls through to trySessionAuth, which loads the row and with it
// the chain. The invariant that buys is worth stating plainly: a session
// carrying actors is always an opaque token whose row carries those actors.
//
// The alternative was carrying the chain in an act claim and populating the
// actor context from it in tryJWTAuth. That is more faithful to RFC 8693 and
// considerably more work, and it would have to round-trip through every
// token format. It is the right follow-up; this is the small, total and
// reversible version of it.
func (e *Engine) newOpaqueSession(
	appID id.AppID, userID id.UserID, cfg account.SessionConfig, dpopJKT string,
) (*session.Session, error) {
	sess, err := account.NewSession(appID, userID, cfg)
	if err != nil {
		return nil, err
	}
	// Same stamping newSession does. Opaque tokens carry the binding on the
	// row, which is the only place a bound opaque token can carry it.
	sess.DPoPJKT = dpopJKT
	return sess, nil
}

// bindSessionToDevice populates connection info on a session and registers
// (or finds) the associated device via fingerprint-based upsert. Device
// registration failure is non-fatal so it never blocks authentication.
func (e *Engine) bindSessionToDevice(ctx context.Context, sess *session.Session, appID id.AppID, envID id.EnvironmentID, ipAddress, userAgent string) {
	sess.EnvID = envID
	sess.IPAddress = ipAddress
	sess.UserAgent = userAgent

	if userAgent == "" {
		return
	}

	browser, os, devType := device.ParseUserAgent(userAgent)
	dev, err := e.RegisterDevice(ctx, &device.Device{
		UserID:      sess.UserID,
		AppID:       appID,
		EnvID:       envID,
		Browser:     browser,
		OS:          os,
		Type:        devType,
		IPAddress:   ipAddress,
		Fingerprint: userAgent,
	})
	if err != nil {
		e.logger.Warn("authsome: bind session to device failed", log.String("error", err.Error()))
		return
	}
	sess.DeviceID = dev.ID
}

// hashIdentifier makes a login identifier searchable in the audit trail
// without storing the address itself.
func hashIdentifier(identifier string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(identifier))))
	return hex.EncodeToString(sum[:])
}

// firstNonEmpty returns the first argument that is not empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// tenantForUser resolves the app a user belongs to for events that only have
// the user id in hand. It returns "" when the user cannot be loaded, which
// the bus reports as an event without a tenant.
func tenantForUser(ctx context.Context, e *Engine, userID id.UserID) string {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil || u == nil {
		return ""
	}
	return u.AppID.String()
}

// auditCritical records an action and refuses to proceed when the trail
// cannot take it. Use it before an irreversible or privileged action.
func (e *Engine) auditCritical(ctx context.Context, event *hook.Event) error {
	if event.Severity == "" {
		event.Severity = hook.SeverityCritical
	}
	if err := e.hooks.EmitCritical(ctx, event); err != nil {
		return fmt.Errorf("authsome: audit trail unavailable: %w", err)
	}
	return nil
}

// checkPasswordHistory verifies that the new password does not match any
// of the user's recent passwords. Returns ErrPasswordReused on match.
func (e *Engine) checkPasswordHistory(ctx context.Context, userID id.UserID, newPassword string) error {
	if e.passwordHistory == nil || e.config.Password.HistoryCount <= 0 {
		return nil
	}
	entries, err := e.passwordHistory.GetPasswordHistory(ctx, userID, e.config.Password.HistoryCount)
	if err != nil {
		e.logger.Warn("authsome: password history lookup failed", log.String("error", err.Error()))
		e.controlDegraded(telemetry.ControlPasswordHistory, "")
		return nil // fail open — don't block the user
	}
	for _, entry := range entries {
		if e.verifyPassword(ctx, entry.Hash, newPassword) == nil {
			return account.ErrPasswordReused
		}
	}
	return nil
}

// savePasswordHistory records the old password hash in the history store.
func (e *Engine) savePasswordHistory(ctx context.Context, userID id.UserID, oldHash string) {
	if e.passwordHistory == nil || e.config.Password.HistoryCount <= 0 || oldHash == "" {
		return
	}
	if err := e.passwordHistory.SavePasswordHash(ctx, userID, oldHash); err != nil {
		e.logger.Warn("authsome: save password history failed", log.String("error", err.Error()))
	}
}

// lockoutKey builds a scoped lockout key from a sign-in request.
func (e *Engine) lockoutKey(req *account.SignInRequest) string {
	return lockoutPrefix(req.AppID, firstNonEmpty(req.Email, req.Username)) + networkPrefix(req.IPAddress)
}

// lockoutPrefix is the part of a lockout key an operator can name: the app
// and the identifier, with the client network appended by lockoutKey. An
// admin unlock resets every key under it.
func lockoutPrefix(appID id.AppID, identifier string) string {
	return appID.String() + ":" + strings.ToLower(strings.TrimSpace(identifier)) + ":"
}

// networkPrefix reduces a client address to its /24 (IPv4) or /64 (IPv6)
// so a lockout counts one attacker's network, not the whole internet: an
// attacker who fails five times must not be able to lock the account's
// owner out from home. An empty or unparsable address maps to "-".
func networkPrefix(ip string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return "-"
	}
	bits := 64
	if addr.Is4() || addr.Is4In6() {
		addr = addr.Unmap()
		bits = 24
	}
	return netip.PrefixFrom(addr, bits).Masked().String()
}

// AdminUnlockUser clears the lockout counters and locks recorded against
// the user's email and username, on every client network, and records the
// action on the trail.
func (e *Engine) AdminUnlockUser(ctx context.Context, adminID, userID id.UserID) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: admin unlock user: %w", err)
	}
	if e.lockout != nil {
		for _, identifier := range []string{u.Email, u.Username} {
			if identifier == "" {
				continue
			}
			if err := e.lockout.ResetPrefix(ctx, lockoutPrefix(u.AppID, identifier)); err != nil {
				return fmt.Errorf("authsome: admin unlock user: %w", err)
			}
		}
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAdminUnlockUser,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     u.AppID.String(),
		Category:   "admin",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})
	return nil
}

// recordFailedSignin audits, emits hooks, records lockout failure, and fires
// the account-locked event when the threshold is crossed.
func (e *Engine) recordFailedSignin(ctx context.Context, req *account.SignInRequest, lockoutKey string) {
	identifier := req.Email
	if identifier == "" {
		identifier = req.Username
	}

	// The trail keeps a hash of the identifier, never the address itself, so
	// a failed attempt is searchable without turning the log into a PII store.
	identifierHash := hashIdentifier(identifier)
	e.hooks.Emit(ctx, &hook.Event{
		Action:   hook.ActionSignIn,
		Resource: hook.ResourceSession,
		Tenant:   req.AppID.String(),
		Err:      account.ErrInvalidCredentials,
		Severity: hook.SeverityWarning,
		Category: "auth",
		Metadata: map[string]string{"identifier_hash": identifierHash},
	})
	e.relayEvent(ctx, "auth.signin.failed", req.AppID.String(), map[string]string{
		"identifier_hash": identifierHash,
	})

	// Record failure in lockout tracker
	if e.lockout != nil {
		attempts, err := e.lockout.RecordFailure(ctx, lockoutKey)
		if err != nil {
			e.logger.Warn("authsome: lockout record failure failed", log.String("error", err.Error()))
			return
		}

		// Check if this failure caused a lockout
		maxAttempts := e.config.Lockout.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = 5
		}
		if attempts >= maxAttempts {
			e.hooks.Emit(ctx, &hook.Event{
				Action:   hook.ActionAccountLocked,
				Resource: hook.ResourceUser,
				Tenant:   req.AppID.String(),
				Severity: hook.SeverityCritical,
				Outcome:  hook.OutcomeFailure,
				Category: "auth",
				Metadata: map[string]string{
					"identifier_hash": identifierHash,
					"attempts":        fmt.Sprintf("%d", attempts),
				},
				// The notification handler needs the address to warn the
				// account owner; the trail must not keep it.
				Private: map[string]string{"email": req.Email},
			})
			e.relayEvent(ctx, "auth.account_locked", req.AppID.String(), map[string]string{
				"identifier_hash": identifierHash,
			})
		}
	}
}

// ──────────────────────────────────────────────────
// Password Management
// ──────────────────────────────────────────────────

// ForgotPassword creates a password reset token for the given email.
// Returns the reset record (token can be sent via email by the caller).
// Returns nil, nil if user not found (avoids email enumeration).
// humanizeDuration renders a duration as a short human-readable string for use
// in notification templates (e.g. "1 hour", "30 minutes"). Falls back to the
// stdlib string form for irregular durations.
func humanizeDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d%time.Hour == 0:
		h := int(d / time.Hour)
		if h == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", h)
	case d%time.Minute == 0:
		m := int(d / time.Minute)
		if m == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", m)
	default:
		return d.String()
	}
}

func (e *Engine) ForgotPassword(ctx context.Context, appID id.AppID, email string) (*account.PasswordReset, error) {
	if err := e.requireStarted(); err != nil {
		return nil, err
	}

	email = strings.ToLower(strings.TrimSpace(email))

	// Reset mail for one address is capped whatever address it is asked
	// from; the route limiter alone lets a rotating attacker flood a victim.
	if err := e.AllowIdentifier(ctx, "forgot-password", appID, email, e.config.RateLimit.ForgotPasswordLimit); err != nil {
		return nil, err
	}

	u, err := e.store.GetUserByAnyEmail(ctx, appID, id.Nil, email)
	if err != nil {
		return nil, nil //nolint:nilerr // intentionally returning nil on auth failure
	}

	ttl := 1 * time.Hour
	pr, err := account.NewPasswordReset(ctx, appID, u.ID, ttl)
	if err != nil {
		return nil, fmt.Errorf("authsome: create password reset: %w", err)
	}

	// env_id is a non-null FK on authsome_password_resets — populate it from the
	// app's default environment, else the insert is rejected (NewPasswordReset
	// does not set it).
	if env, envErr := e.GetDefaultEnvironment(ctx, appID); envErr == nil && env != nil {
		pr.EnvID = env.ID
	} else {
		e.logger.Warn("authsome: no default environment resolved for password reset env_id", log.String("app_id", appID.String()))
	}

	if storeErr := e.store.CreatePasswordReset(ctx, pr); storeErr != nil {
		e.logger.Warn("authsome: store password reset failed", log.String("error", storeErr.Error()))
		return nil, fmt.Errorf("authsome: store password reset: %w", storeErr)
	}

	// u.Email may be empty when the user is loaded via the multi-email lookup
	// (the address lives in the user_emails table). Fall back to the looked-up
	// address so the notification always has a recipient.
	notifyEmail := u.Email
	if notifyEmail == "" {
		notifyEmail = email
	}

	// Emit the password-reset hook so a delivery handler (the herald
	// notification plugin or a custom mailer) can send the reset link. The
	// token is high-entropy (32 bytes), so carrying it in the link is safe.
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionPasswordReset,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     appID.String(),
		Category:   "auth",
		Metadata: map[string]string{
			// expires_at is the absolute timestamp; expires_in is the
			// human-readable duration the reset template renders ("This link
			// expires in {{.expires_in}}"). Herald does not apply template
			// variable defaults at render time, so we must supply it.
			"expires_at": pr.ExpiresAt.UTC().Format(time.RFC3339),
			"expires_in": humanizeDuration(ttl),
		},
		// Delivery data only. The token is a live credential and the address
		// is personal data; neither may reach the audit trail.
		Private: map[string]string{
			"email":     notifyEmail,
			"user_name": u.Name(),
			"token":     pr.Token,
		},
	})

	e.relayEvent(ctx, "auth.forgot_password", appID.String(), map[string]string{
		"user_id": u.ID.String(),
		"email":   u.Email,
	})

	return pr, nil
}

// ResetPassword resets a user's password using a reset token.
func (e *Engine) ResetPassword(ctx context.Context, token, newPassword string) error {
	if err := e.requireStarted(); err != nil {
		return err
	}

	pr, err := e.store.GetPasswordReset(ctx, token)
	if err != nil {
		return account.ErrInvalidCredentials
	}

	if pr.Consumed || time.Now().After(pr.ExpiresAt) {
		return account.ErrInvalidCredentials
	}

	policy := e.passwordPolicy()
	if validateErr := policy.ValidatePassword(newPassword); validateErr != nil {
		return validateErr
	}

	// Breach check
	if policy.CheckBreached {
		if e.passwordBreached(ctx, pr.AppID.String(), newPassword) {
			return account.ErrPasswordBreached
		}
	}

	u, err := e.store.GetUser(ctx, pr.UserID)
	if err != nil {
		return fmt.Errorf("authsome: get user: %w", err)
	}

	// Password history check
	if historyErr := e.checkPasswordHistory(ctx, u.ID, newPassword); historyErr != nil {
		return historyErr
	}

	hash, err := e.hashPassword(ctx, newPassword, policy)
	if err != nil {
		return err
	}

	oldHash := u.PasswordHash
	now := time.Now()
	u.PasswordHash = hash
	u.PasswordChangedAt = &now
	u.UpdatedAt = now
	if updateErr := e.store.UpdateUser(ctx, u); updateErr != nil {
		return fmt.Errorf("authsome: update user: %w", updateErr)
	}

	e.savePasswordHistory(ctx, u.ID, oldHash)

	if consumeErr := e.store.ConsumePasswordReset(ctx, token); consumeErr != nil {
		return fmt.Errorf("authsome: consume reset: %w", consumeErr)
	}

	_ = e.store.DeleteUserSessions(ctx, pr.UserID) //nolint:errcheck // best-effort cleanup

	// A completed reset means the password changed — emit ActionPasswordChange
	// (the "your password was changed" confirmation), NOT ActionPasswordReset.
	// ActionPasswordReset is the reset-*requested* event (it sends the "Reset
	// your password" link email); emitting it here re-sent that link email
	// after the user had already reset their password.
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionPasswordChange,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     pr.AppID.String(),
		Category:   "auth",
		Metadata:   map[string]string{"via": "reset"},
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "auth.password_reset", pr.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})

	return nil
}

// ChangePassword changes a user's password (requires current password).
//
// It returns ErrDelegatedSession when ctx carries an agent or delegated
// session: whoever sets the password can sign in as the user from then on.
func (e *Engine) ChangePassword(ctx context.Context, userID id.UserID, currentPassword, newPassword string) error {
	if err := middleware.RefuseDelegated(ctx); err != nil {
		return err
	}
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: get user: %w", err)
	}

	if verifyErr := e.verifyPassword(ctx, u.PasswordHash, currentPassword); verifyErr != nil {
		return account.ErrInvalidCredentials
	}

	policy := e.passwordPolicy()
	if validateErr := policy.ValidatePassword(newPassword); validateErr != nil {
		return validateErr
	}

	// Breach check
	if policy.CheckBreached {
		if e.passwordBreached(ctx, u.AppID.String(), newPassword) {
			return account.ErrPasswordBreached
		}
	}

	// Password history check
	if historyErr := e.checkPasswordHistory(ctx, userID, newPassword); historyErr != nil {
		return historyErr
	}

	hash, err := e.hashPassword(ctx, newPassword, policy)
	if err != nil {
		return err
	}

	oldHash := u.PasswordHash
	now := time.Now()
	u.PasswordHash = hash
	u.PasswordChangedAt = &now
	u.UpdatedAt = now
	if updateErr := e.store.UpdateUser(ctx, u); updateErr != nil {
		return fmt.Errorf("authsome: update user: %w", updateErr)
	}

	e.savePasswordHistory(ctx, userID, oldHash)

	// A password change is usually a response to a suspected compromise, so
	// every other session is ended; the session that made the change stays.
	keep, _ := middleware.SessionIDFrom(ctx)
	if revokeErr := e.RevokeOtherUserSessions(ctx, userID, keep); revokeErr != nil {
		e.logger.Warn("authsome: revoke other sessions after password change failed",
			log.String("user_id", userID.String()),
			log.String("error", revokeErr.Error()),
		)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionPasswordChange,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     u.AppID.String(),
		Category:   "auth",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "auth.password_changed", u.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})

	return nil
}

// EmailVerificationTTL is the lifetime of a freshly issued email
// verification token. 24h is the default operators expect for "click
// the link in your inbox" flows; the token can always be reissued.
const EmailVerificationTTL = 24 * time.Hour

// SendEmailVerification mints a fresh email-verification token for a
// known user, persists it, and emits the auth.email_verification_requested
// hook so subscribers (notification plugin, custom mailers) can deliver
// the verification link. Caller-side code should use this instead of
// touching the verification store directly so the hook always fires.
//
// Returns the new token so callers that bypass the hook (e.g. tests
// driving the engine in-process) can complete the flow inline.
func (e *Engine) SendEmailVerification(ctx context.Context, u *user.User) (string, error) {
	if err := e.requireStarted(); err != nil {
		return "", err
	}
	if u == nil {
		return "", fmt.Errorf("authsome: send email verification: nil user")
	}

	// Delegate to the canonical OTP issue path so signup and resend deliver the
	// same 6-digit code (the notification layer renders {{code}}).
	code, err := e.issueEmailVerificationForUser(ctx, u)
	if err != nil {
		return "", err
	}

	return code, nil
}

// ResendEmailVerification is the public, enumeration-safe entry
// point used by the dashboard "resend verification email" CTA and
// by POST /v1/verify-email/resend. It returns nil whether or not a
// matching user exists or is already verified — leaking either
// signal would let an unauthenticated probe enumerate registered
// addresses (the same trap closed on /v1/signup in Phase 2A).
//
// Callers that legitimately need the lookup outcome (e.g. an
// authenticated user re-requesting their own verification email)
// should call SendEmailVerification directly with a hydrated user.
func (e *Engine) ResendEmailVerification(ctx context.Context, appID id.AppID, email string) error {
	if err := e.requireStarted(); err != nil {
		return err
	}
	if email == "" {
		return nil
	}
	u, err := e.store.GetUserByAnyEmail(ctx, appID, id.Nil, email)
	if err != nil || u == nil {
		// Silent no-op: don't reveal that the email is unregistered.
		return nil
	}
	if u.EmailVerified {
		// Silent no-op: don't reveal verified-vs-unverified state.
		return nil
	}
	if _, sendErr := e.SendEmailVerification(ctx, u); sendErr != nil {
		// Log but don't surface to the caller — same enumeration
		// reasoning. Operators can correlate via audit/log.
		e.logger.Warn("authsome: resend verification email failed",
			log.String("user_id", u.ID.String()),
			log.String("error", sendErr.Error()))
	}
	return nil
}

// VerifyEmail verifies a user's email using a verification token.
func (e *Engine) VerifyEmail(ctx context.Context, token string) error {
	if err := e.requireStarted(); err != nil {
		return err
	}

	v, err := e.store.GetVerification(ctx, token)
	if err != nil {
		return account.ErrInvalidCredentials
	}

	if v.Consumed || time.Now().After(v.ExpiresAt) {
		return account.ErrInvalidCredentials
	}

	// ErrNotFound means the token was consumed between the read above and
	// this write — treat a lost race as an invalid token, not an internal
	// error, so one token verifies exactly once.
	if consumeErr := e.store.ConsumeVerification(ctx, token); consumeErr != nil {
		if errors.Is(consumeErr, store.ErrNotFound) {
			return account.ErrInvalidCredentials
		}
		return fmt.Errorf("authsome: consume verification: %w", consumeErr)
	}

	u, err := e.store.GetUser(ctx, v.UserID)
	if err != nil {
		return fmt.Errorf("authsome: get user: %w", err)
	}

	u.EmailVerified = true
	u.UpdatedAt = time.Now()
	if updateErr := e.store.UpdateUser(ctx, u); updateErr != nil {
		return fmt.Errorf("authsome: update user: %w", updateErr)
	}
	e.markEmailRowVerified(ctx, u)
	e.promoteVerifiedOwner(ctx, u)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEmailVerify,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     v.AppID.String(),
		Category:   "auth",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "user.email_verified", v.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})

	return nil
}

// emailVerificationTTL is how long an email OTP code stays valid.
const emailVerificationTTL = 15 * time.Minute

// maxEmailVerificationAttempts caps wrong-code entries before a fresh code must
// be requested (mitigates brute-forcing the 6-digit code).
const maxEmailVerificationAttempts = 5

// IssueEmailVerification mints a fresh 6-digit OTP for the user's email and
// fires ActionEmailVerificationRequested carrying the code so the notification
// layer can deliver it. Safe to call repeatedly (e.g. resend).
func (e *Engine) IssueEmailVerification(ctx context.Context, userID id.UserID) error {
	if err := e.requireStarted(); err != nil {
		return err
	}
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: get user: %w", err)
	}
	_, err = e.issueEmailVerificationForUser(ctx, u)
	return err
}

// issueEmailVerificationForUser mints a 6-digit OTP, persists it, and fires
// ActionEmailVerificationRequested carrying the code. It is the single canonical
// issue path shared by SignUp, SendEmailVerification, and resend. Returns the
// generated code.
func (e *Engine) issueEmailVerificationForUser(ctx context.Context, u *user.User) (string, error) {
	v, err := account.NewEmailVerificationCode(u.AppID, u.ID, emailVerificationTTL)
	if err != nil {
		return "", fmt.Errorf("authsome: new email verification: %w", err)
	}
	// env_id is a non-null FK on authsome_verifications — populate it from the
	// app's default environment, else the insert is rejected.
	if env, envErr := e.GetDefaultEnvironment(ctx, u.AppID); envErr == nil && env != nil {
		v.EnvID = env.ID
	} else {
		e.logger.Warn("authsome: no default environment resolved for verification env_id", log.String("app_id", u.AppID.String()))
	}
	// Only the newest code is ever checked (VerifyEmailCode reads the latest
	// active verification), so retire the ones this code replaces. That
	// keeps a resend from leaving live-looking codes behind and makes the
	// latest one unambiguous when two are issued within one clock tick.
	for range maxEmailVerificationAttempts {
		prior, priorErr := e.store.GetActiveEmailVerification(ctx, u.ID)
		if priorErr != nil {
			break
		}
		prior.Consumed = true
		if updErr := e.store.UpdateVerification(ctx, prior); updErr != nil {
			break
		}
	}
	if createErr := e.store.CreateVerification(ctx, v); createErr != nil {
		return "", fmt.Errorf("authsome: create verification: %w", createErr)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEmailVerificationRequested,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     u.AppID.String(),
		Category:   "auth",
		Metadata: map[string]string{
			"expires_at": v.ExpiresAt.UTC().Format(time.RFC3339),
		},
		// The code is a live credential; it travels to the notification
		// handler only.
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
			"code":      v.Token,
		},
	})
	return v.Token, nil
}

// VerifyEmailCode verifies a user's email using the 6-digit OTP code they were
// emailed. It enforces expiry and a maximum number of attempts, and uses a
// constant-time comparison to avoid leaking the code via timing.
func (e *Engine) VerifyEmailCode(ctx context.Context, userID id.UserID, code string) error {
	if err := e.requireStarted(); err != nil {
		return err
	}

	v, err := e.store.GetActiveEmailVerification(ctx, userID)
	if err != nil {
		return account.ErrInvalidCredentials
	}
	if v.Consumed || time.Now().After(v.ExpiresAt) {
		return account.ErrInvalidCredentials
	}
	if v.Attempts >= maxEmailVerificationAttempts {
		return account.ErrTooManyAttempts
	}

	// The store keeps only the hash of the code, so the comparison is between
	// digests. Constant time still matters: it keeps the compare's timing
	// independent of how many leading bytes happen to match.
	if subtle.ConstantTimeCompare([]byte(v.TokenHash), []byte(store.HashToken(code))) != 1 {
		v.Attempts++
		_ = e.store.UpdateVerification(ctx, v) //nolint:errcheck // best-effort attempt tracking
		return account.ErrInvalidCredentials
	}

	v.Consumed = true
	if updateErr := e.store.UpdateVerification(ctx, v); updateErr != nil {
		return fmt.Errorf("authsome: consume verification: %w", updateErr)
	}

	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: get user: %w", err)
	}
	u.EmailVerified = true
	u.UpdatedAt = time.Now()
	if updateErr := e.store.UpdateUser(ctx, u); updateErr != nil {
		return fmt.Errorf("authsome: update user: %w", updateErr)
	}
	e.markEmailRowVerified(ctx, u)
	e.promoteVerifiedOwner(ctx, u)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEmailVerify,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     u.AppID.String(),
		Category:   "auth",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "user.email_verified", u.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})

	return nil
}

// MarkEmailVerified records that u has proved their inbox by some means
// other than the email-verification code, such as a magic link or a
// sign-in code, which already went to that address. It persists
// EmailVerified, claims a platform owner slot the way a verified sign-up
// does, and emits the same email-verified hook and relay event. A user
// whose email is already verified is left as it is.
func (e *Engine) MarkEmailVerified(ctx context.Context, u *user.User) error {
	if u == nil {
		return nil
	}
	if u.EmailVerified {
		// The row may predate the two being kept in step.
		e.markEmailRowVerified(ctx, u)
		return nil
	}
	u.EmailVerified = true
	u.UpdatedAt = time.Now()
	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: update user: %w", err)
	}
	e.markEmailRowVerified(ctx, u)
	e.promoteVerifiedOwner(ctx, u)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEmailVerify,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     u.AppID.String(),
		Category:   "auth",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "user.email_verified", u.AppID.String(), map[string]string{
		"user_id": u.ID.String(),
	})
	return nil
}

// ──────────────────────────────────────────────────
// Device Management
// ──────────────────────────────────────────────────

// ListUserDevices returns all devices for a user.
func (e *Engine) ListUserDevices(ctx context.Context, userID id.UserID) ([]*device.Device, error) {
	return e.store.ListUserDevices(ctx, userID)
}

// ListAllDevices returns the most recent devices across all users, up to limit.
func (e *Engine) ListAllDevices(ctx context.Context, limit int) ([]*device.Device, error) {
	return e.store.ListDevices(ctx, limit)
}

// ListAppDevices returns the app's most recently seen devices, up to limit.
func (e *Engine) ListAppDevices(ctx context.Context, appID id.AppID, limit int) ([]*device.Device, error) {
	if lister, ok := UnwrapStore(e.store).(device.AppLister); ok {
		return lister.ListAppDevices(ctx, appID, limit)
	}
	all, err := e.store.ListDevices(ctx, foreignRowScan)
	if err != nil {
		return nil, err
	}
	return firstOfApp(all, appID, limit, func(d *device.Device) id.AppID { return d.AppID }), nil
}

// GetDevice returns a device by ID.
func (e *Engine) GetDevice(ctx context.Context, deviceID id.DeviceID) (*device.Device, error) {
	return e.store.GetDevice(ctx, deviceID)
}

// DeleteDevice removes a device.
func (e *Engine) DeleteDevice(ctx context.Context, deviceID id.DeviceID) error {
	if err := e.store.DeleteDevice(ctx, deviceID); err != nil {
		return fmt.Errorf("authsome: delete device: %w", err)
	}
	return nil
}

// TrustDevice marks a device as trusted.
func (e *Engine) TrustDevice(ctx context.Context, deviceID id.DeviceID) (*device.Device, error) {
	d, err := e.store.GetDevice(ctx, deviceID)
	if err != nil {
		return nil, fmt.Errorf("authsome: trust device: %w", err)
	}

	d.Trusted = true
	d.UpdatedAt = time.Now()
	if err := e.store.UpdateDevice(ctx, d); err != nil {
		return nil, fmt.Errorf("authsome: trust device: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     "device.trust",
		Resource:   hook.ResourceDevice,
		ResourceID: d.ID.String(),
		ActorID:    d.UserID.String(),
		Category:   hook.CategoryAuth,
	})
	e.relayEvent(ctx, "device.trusted", d.AppID.String(), map[string]string{
		"device_id": d.ID.String(),
		"user_id":   d.UserID.String(),
	})

	return d, nil
}

// RegisterDevice creates or updates a device using fingerprint-based upsert.
func (e *Engine) RegisterDevice(ctx context.Context, d *device.Device) (*device.Device, error) {
	// Try to find an existing device by fingerprint
	if d.Fingerprint != "" {
		existing, err := e.store.GetDeviceByFingerprint(ctx, d.UserID, d.Fingerprint)
		if err == nil {
			// Device already exists — update last seen
			existing.LastSeenAt = time.Now()
			existing.IPAddress = d.IPAddress
			existing.UpdatedAt = time.Now()
			if err := e.store.UpdateDevice(ctx, existing); err != nil {
				return nil, fmt.Errorf("authsome: register device: update: %w", err)
			}
			return existing, nil
		}
		// Not found — fall through to create
	}

	// Create new device
	if d.ID.String() == "" {
		d.ID = id.NewDeviceID()
	}
	now := time.Now()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
		d.UpdatedAt = now
		d.LastSeenAt = now
	}

	if err := e.store.CreateDevice(ctx, d); err != nil {
		return nil, fmt.Errorf("authsome: register device: create: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     "device.register",
		Resource:   hook.ResourceDevice,
		ResourceID: d.ID.String(),
		ActorID:    d.UserID.String(),
		Category:   hook.CategoryAuth,
	})
	e.relayEvent(ctx, "device.registered", d.AppID.String(), map[string]string{
		"device_id": d.ID.String(),
		"user_id":   d.UserID.String(),
	})

	return d, nil
}

// ──────────────────────────────────────────────────
// Webhook Management
// ──────────────────────────────────────────────────

// rbacStore returns the RBAC store backed by Warden. Warden is required for
// all RBAC operations. Callers should guard with hasRBACStore() first.
func (e *Engine) rbacStore() rbac.Store {
	if e.wardenEng == nil {
		panic("authsome: rbacStore() called but warden is not configured; warden is required for RBAC")
	}
	return rbac.NewWardenStore(e.wardenEng)
}

// hasRBACStore reports whether the Warden engine is available for RBAC operations.
func (e *Engine) hasRBACStore() bool {
	return e.wardenEng != nil
}

// ──────────────────────────────────────────────────
// RBAC Management
// ──────────────────────────────────────────────────

// CreateRole creates a new RBAC role.
func (e *Engine) CreateRole(ctx context.Context, r *rbac.Role) error {
	if r.CreatedAt.IsZero() {
		now := time.Now()
		r.CreatedAt = now
		r.UpdatedAt = now
	}

	if err := e.rbacStore().CreateRole(ctx, r); err != nil {
		return fmt.Errorf("authsome: create role: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleCreate,
		Resource:   hook.ResourceRole,
		ResourceID: r.ID,
		Tenant:     r.AppID,
		Category:   hook.CategoryAccess,
	})
	e.relayEvent(ctx, "rbac.role.created", r.AppID, map[string]string{
		"role_id":   r.ID,
		"role_slug": r.Slug,
	})

	return nil
}

// GetRole returns a role by ID within an app. A role owned by another app
// is reported as not found.
func (e *Engine) GetRole(ctx context.Context, appID id.AppID, roleID id.RoleID) (*rbac.Role, error) {
	return e.rbacStore().GetRole(ctx, appID.String(), roleID.String())
}

// GetRoleBySlug returns a role by slug within an app.
func (e *Engine) GetRoleBySlug(ctx context.Context, appID id.AppID, slug string) (*rbac.Role, error) {
	return e.rbacStore().GetRoleBySlug(ctx, appID.String(), slug)
}

// GetRoleParent returns the role r inherits from, found the way warden
// finds it: by r's parent slug, in r's own namespace within the app.
// GetRoleBySlug searches several namespaces and can land on another role
// with the same slug. It returns rbac.ErrRoleNotFound when r has no parent
// or warden reports the parent missing; any other failure comes back as an
// error, so a caller deciding a grant can refuse it.
func (e *Engine) GetRoleParent(ctx context.Context, appID id.AppID, r *rbac.Role) (*rbac.Role, error) {
	if r.ParentID == "" {
		return nil, rbac.ErrRoleNotFound
	}
	if e.wardenEng == nil {
		return nil, fmt.Errorf("authsome: get role parent: warden is not configured")
	}
	wr, err := e.wardenEng.Store().GetRoleBySlug(ctx, appID.String(), r.NamespacePath, r.ParentID)
	if errors.Is(err, warden.ErrRoleNotFound) {
		return nil, rbac.ErrRoleNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("authsome: get role parent: %w", err)
	}
	return rbac.FromWardenRole(wr), nil
}

// UpdateRole updates an existing RBAC role.
func (e *Engine) UpdateRole(ctx context.Context, r *rbac.Role) error {
	r.UpdatedAt = time.Now()
	if err := e.rbacStore().UpdateRole(ctx, r); err != nil {
		return fmt.Errorf("authsome: update role: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleUpdate,
		Resource:   hook.ResourceRole,
		ResourceID: r.ID,
		Tenant:     r.AppID,
		Category:   hook.CategoryAccess,
	})

	return nil
}

// DeleteRole deletes an app's RBAC role and cascades to its permissions and
// assignments.
func (e *Engine) DeleteRole(ctx context.Context, appID id.AppID, roleID id.RoleID) error {
	if err := e.rbacStore().DeleteRole(ctx, appID.String(), roleID.String()); err != nil {
		return fmt.Errorf("authsome: delete role: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleDelete,
		Resource:   hook.ResourceRole,
		ResourceID: roleID.String(),
		Tenant:     appID.String(),
		Category:   hook.CategoryAccess,
	})

	return nil
}

// ListRoles returns all roles for an app.
func (e *Engine) ListRoles(ctx context.Context, appID id.AppID) ([]*rbac.Role, error) {
	return e.rbacStore().ListRoles(ctx, appID.String())
}

// AddPermission adds a permission to one of the app's roles.
func (e *Engine) AddPermission(ctx context.Context, appID id.AppID, p *rbac.Permission) error {
	if err := e.rbacStore().AddPermission(ctx, appID.String(), p); err != nil {
		return fmt.Errorf("authsome: add permission: %w", err)
	}
	return nil
}

// RemovePermission removes one of the app's permissions.
func (e *Engine) RemovePermission(ctx context.Context, appID id.AppID, permID id.PermissionID) error {
	if err := e.rbacStore().RemovePermission(ctx, appID.String(), permID.String()); err != nil {
		return fmt.Errorf("authsome: remove permission: %w", err)
	}
	return nil
}

// ListRolePermissions returns all permissions for one of the app's roles.
func (e *Engine) ListRolePermissions(ctx context.Context, appID id.AppID, roleID id.RoleID) ([]*rbac.Permission, error) {
	return e.rbacStore().ListRolePermissions(ctx, appID.String(), roleID.String())
}

// AssignUserRole assigns one of the app's roles to a user. A role owned by
// another app is refused as not found.
func (e *Engine) AssignUserRole(ctx context.Context, appID id.AppID, ur *rbac.UserRole) error {
	if ur.AssignedAt.IsZero() {
		ur.AssignedAt = time.Now()
	}

	if err := e.rbacStore().AssignUserRole(ctx, appID.String(), ur); err != nil {
		return fmt.Errorf("authsome: assign user role: %w", err)
	}
	if uid, parseErr := id.ParseUserID(ur.UserID); parseErr == nil {
		e.restampUserSessions(ctx, uid)
	}

	// Resolve names for notification template variables (best-effort).
	hookMeta := e.buildRoleHookMetadata(ctx, appID, ur.UserID, ur.RoleID)
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleAssign,
		Resource:   hook.ResourceRole,
		ResourceID: ur.RoleID,
		ActorID:    ur.UserID,
		Tenant:     appID.String(),
		Metadata:   hookMeta,
		Category:   hook.CategoryAccess,
	})

	return nil
}

// UnassignUserRole removes one of the app's roles from a user.
func (e *Engine) UnassignUserRole(ctx context.Context, appID id.AppID, userID id.UserID, roleID id.RoleID) error {
	if err := e.rbacStore().UnassignUserRole(ctx, appID.String(), userID.String(), roleID.String()); err != nil {
		return fmt.Errorf("authsome: unassign user role: %w", err)
	}
	// A revoked role must stop working now, not at the next refresh.
	e.restampUserSessions(ctx, userID)

	// Resolve names for notification template variables (best-effort).
	hookMeta := e.buildRoleHookMetadata(ctx, appID, userID.String(), roleID.String())
	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleUnassign,
		Resource:   hook.ResourceRole,
		ResourceID: roleID.String(),
		ActorID:    userID.String(),
		Tenant:     appID.String(),
		Metadata:   hookMeta,
		Category:   hook.CategoryAccess,
	})

	return nil
}

// buildRoleHookMetadata resolves user and role names for notification templates.
// All lookups are best-effort — missing fields are simply omitted.
func (e *Engine) buildRoleHookMetadata(ctx context.Context, appID id.AppID, userIDStr, roleIDStr string) map[string]string {
	meta := make(map[string]string, 4)
	if uid, err := id.ParseUserID(userIDStr); err == nil {
		if u, err := e.store.GetUser(ctx, uid); err == nil {
			meta["user_name"] = u.Name()
			meta["email"] = u.Email
		}
	}
	if role, err := e.rbacStore().GetRole(ctx, appID.String(), roleIDStr); err == nil {
		meta["new_role"] = role.Name
	}
	return meta
}

// ListUserRoles returns all roles assigned to a user within the platform app scope.
func (e *Engine) ListUserRoles(ctx context.Context, userID id.UserID) ([]*rbac.Role, error) {
	if appID := e.PlatformAppID(); !appID.IsNil() {
		return e.rbacStore().ListUserRolesForApp(ctx, appID.String(), userID.String())
	}
	// Fallback to config.AppID (e.g. tests that skip bootstrap).
	if e.config.AppID != "" {
		return e.rbacStore().ListUserRolesForApp(ctx, e.config.AppID, userID.String())
	}
	return e.rbacStore().ListUserRoles(ctx, userID.String())
}

// ListUserRolesInApp returns the roles assigned to userID within the
// given appID. Use this when the caller's session app differs from the
// app the role assignments live in (e.g. cross-app admin tooling like
// TwinOS studio, where each workspace owns a separate Authsome App
// but the calling API key authenticates against the platform App).
func (e *Engine) ListUserRolesInApp(ctx context.Context, appID id.AppID, userID id.UserID) ([]*rbac.Role, error) {
	return e.rbacStore().ListUserRolesForApp(ctx, appID.String(), userID.String())
}

// ListUsersWithRole returns the user IDs of all subjects that hold the named
// role slug within the given app. It queries the warden assignments store
// directly because the rbac.Store interface exposes only a user→roles
// direction, not the reverse. Returns an empty slice (not an error) when no
// assignments exist.
func (e *Engine) ListUsersWithRole(ctx context.Context, appID id.AppID, roleSlug string) ([]id.UserID, error) {
	if e.wardenEng == nil {
		return nil, fmt.Errorf("rbac: warden engine not initialized")
	}

	// Resolve the role so we have its warden ID.
	role, err := e.GetRoleBySlug(ctx, appID, roleSlug)
	if err != nil || role == nil {
		return nil, fmt.Errorf("authsome: role %q not found in app %s: %w", roleSlug, appID, err)
	}

	// Parse the role ID into a warden RoleID. The role ID stored in
	// rbac.Role.ID is in warden format ("role_xxx").
	wRoleID, parseErr := wardenid.ParseRoleID(role.ID)
	if parseErr != nil {
		// Fallback: try stripping the authsome prefix and re-parsing.
		parts := strings.SplitN(role.ID, "_", 2)
		if len(parts) == 2 {
			wRoleID, parseErr = wardenid.ParseRoleID(string(wardenid.PrefixRole) + "_" + parts[1])
		}
		if parseErr != nil {
			return nil, fmt.Errorf("authsome: invalid role id %q: %w", role.ID, parseErr)
		}
	}

	assignments, err := e.wardenEng.Store().ListAssignments(ctx, &wardenassign.ListFilter{
		TenantID:    appID.String(),
		RoleID:      &wRoleID,
		SubjectKind: "user",
	})
	if err != nil {
		return nil, fmt.Errorf("authsome: list assignments for role %q: %w", roleSlug, err)
	}

	userIDs := make([]id.UserID, 0, len(assignments))
	for _, a := range assignments {
		uid, parseErr := id.ParseUserID(a.SubjectID)
		if parseErr != nil {
			continue // skip malformed entries
		}
		userIDs = append(userIDs, uid)
	}
	return userIDs, nil
}

// GetRoleChildren returns the direct child roles of one of the app's roles.
func (e *Engine) GetRoleChildren(ctx context.Context, appID id.AppID, roleID id.RoleID) ([]*rbac.Role, error) {
	return e.rbacStore().GetRoleChildren(ctx, appID.String(), roleID.String())
}

// HasPermission checks whether a user has a specific permission.
//
// Preserved as-is for plugin.PermissionChecker and for every caller that has a
// user ID and no chain: it is Can with an empty chain, so the walk of the role
// hierarchy and the inheritance behaviour are exactly what they were before
// Can existed. The decision and reason Can logs on denial come from checkOne,
// which now carries the full *warden.CheckResult for every hop rather than
// only the subject's, so nothing here is worse off for having moved.
func (e *Engine) HasPermission(ctx context.Context, userID id.UserID, action, resource string) (bool, error) {
	allowed, err := e.Can(ctx, principal.UserRef(userID), nil, action, resource)
	if err != nil {
		e.logger.Warn("authsome: HasPermission error",
			log.String("user_id", userID.String()),
			log.String("action", action),
			log.String("resource", resource),
			log.String("error", err.Error()),
		)
		return false, err
	}

	if !allowed {
		// Keep the existing tenant diagnostics verbatim: they are what
		// operators use to work out which app a denial came from. The
		// decision and reason fields are logged by Can itself, where they
		// are available for whichever hop actually denied.
		forgeAppID := ""
		forgeOrgID := ""
		if s, ok := forge.ScopeFrom(ctx); ok {
			forgeAppID = s.AppID()
			forgeOrgID = s.OrgID()
		}

		e.logger.Warn("authsome: HasPermission denied",
			log.String("user_id", userID.String()),
			log.String("action", action),
			log.String("resource", resource),
			log.String("forge_app_id", forgeAppID),
			log.String("forge_org_id", forgeOrgID),
			log.String("platform_app_id", e.PlatformAppID().String()),
		)
	}

	return allowed, nil
}

// EnsureDefaultRole assigns the default Warden role to a user if they don't
// already have one. For the platform app this is "platform_user"; for regular
// apps it is "user". Errors are silently ignored to avoid blocking user creation.
func (e *Engine) EnsureDefaultRole(ctx context.Context, appID id.AppID, userID id.UserID) {
	if !e.hasRBACStore() {
		return
	}

	// Determine default role slug based on app type.
	slug := rbac.AppUserSlug // "user"
	if appID == e.PlatformAppID() {
		slug = rbac.PlatformUserSlug // "platform_user"
	}

	role, err := e.GetRoleBySlug(ctx, appID, slug)
	if err != nil || role == nil {
		return
	}

	// Assign role (ignore duplicate assignment errors).
	_ = e.AssignUserRole(ctx, appID, &rbac.UserRole{ //nolint:errcheck // best-effort role assign
		UserID: userID.String(),
		RoleID: role.ID,
	})
}

// markEmailRowVerified marks u's primary address verified in the user's
// email set, matching u.EmailVerified. Social and SSO sign-in link an
// existing account only through a verified row, so a row left unverified
// after the inbox was proved turned a Google sign-in into a second,
// emailless account. Best effort: a user with no row (one created before
// email sets existed) is left alone, and a failure is logged.
func (e *Engine) markEmailRowVerified(ctx context.Context, u *user.User) {
	if u == nil || u.Email == "" {
		return
	}
	if err := e.store.MarkUserEmailVerified(ctx, u.ID, u.Email); err != nil && !errors.Is(err, store.ErrNotFound) && e.logger != nil {
		e.logger.Warn("authsome: mark email row verified",
			log.String("user_id", u.ID.String()), log.String("error", err.Error()))
	}
}

// promoteVerifiedOwner grants the platform-owner role to a user whose email
// has just been verified, when either:
//   - fewer than bootstrapCfg.InitialOwnerCount owners exist on the platform
//     app (the slot-based bootstrap), or
//   - the user's email is listed in bootstrapCfg.InitialOwners
//     (case-insensitive).
//
// Ownership is only ever claimed through this path, so an unverified
// sign-up never holds it. The promotion is serialised by ownerMu so two
// concurrent verifications cannot both take the last slot. Callers pass the
// user after EmailVerified has been persisted.
func (e *Engine) promoteVerifiedOwner(ctx context.Context, u *user.User) {
	if u == nil || !u.EmailVerified || !e.hasRBACStore() || e.bootstrapCfg == nil {
		return
	}

	appID := u.AppID
	platformID := e.PlatformAppID()
	if appID.IsNil() || platformID.IsNil() || appID != platformID {
		return
	}

	e.ownerMu.Lock()
	defer e.ownerMu.Unlock()

	shouldPromote := false

	// Case 1: an owner slot is still open (N = InitialOwnerCount).
	if slots := e.bootstrapCfg.InitialOwnerCount; slots > 0 {
		owners, err := e.ListUsersWithRole(ctx, appID, rbac.PlatformOwnerSlug)
		if err != nil {
			e.logger.Warn("authsome: could not count platform owners",
				log.String("app_id", appID.String()),
				log.String("error", err.Error()),
			)
		} else if len(owners) < slots {
			shouldPromote = true
		}
		for _, existing := range owners {
			if existing == u.ID {
				return // already an owner
			}
		}
	}

	// Case 2: email is in the InitialOwners list (case-insensitive).
	if !shouldPromote && len(e.bootstrapCfg.InitialOwners) > 0 {
		email := strings.ToLower(strings.TrimSpace(u.Email))
		for _, owner := range e.bootstrapCfg.InitialOwners {
			if strings.ToLower(strings.TrimSpace(owner)) == email {
				shouldPromote = true
				break
			}
		}
	}

	if !shouldPromote {
		return
	}

	ownerRole, err := e.GetRoleBySlug(ctx, appID, rbac.PlatformOwnerSlug)
	if err != nil || ownerRole == nil {
		e.logger.Warn("authsome: could not find platform_owner role for owner promotion",
			log.String("app_id", appID.String()),
			log.String("error", fmt.Sprintf("%v", err)),
		)
		return
	}

	if err := e.AssignUserRole(ctx, appID, &rbac.UserRole{
		UserID: u.ID.String(),
		RoleID: ownerRole.ID,
	}); err != nil {
		e.logger.Warn("authsome: failed to promote user to platform_owner",
			log.String("user_id", u.ID.String()),
			log.String("error", err.Error()),
		)
		return
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionRoleAssign,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    u.ID.String(),
		Tenant:     appID.String(),
		Category:   "access",
		Severity:   hook.SeverityCritical,
		Reason:     "platform owner claimed on email verification",
		Metadata: map[string]string{
			"role": rbac.PlatformOwnerSlug,
		},
	})

	e.logger.Info("authsome: promoted verified user to platform_owner",
		log.String("user_id", u.ID.String()),
		log.String("app_id", appID.String()),
	)
}

// ensureWardenScope ensures the context has a warden tenant scope set.
// All RBAC roles (platform-owner, platform-admin, platform-user, and any
// app-specific roles) are stored in warden with tenant_id = appID — not
// the org ID. We therefore always use appID as the warden tenant so that
// role lookups succeed regardless of whether the session is org-scoped.
// When org-level RBAC is introduced, this function should be extended to
// check both tenants or use namespace paths for org isolation.
func (e *Engine) ensureWardenScope(ctx context.Context) context.Context {
	if e.wardenEng == nil {
		return ctx
	}

	// If a forge scope is present, always use the app ID as the warden
	// tenant. Org scope does not change where roles are stored.
	if s, ok := forge.ScopeFrom(ctx); ok {
		appID := s.AppID()
		return warden.WithTenant(ctx, appID, appID)
	}

	// No forge scope at all — inject the platform app ID as tenant.
	appID := e.PlatformAppID()
	if !appID.IsNil() {
		return warden.WithTenant(ctx, appID.String(), appID.String())
	}
	// Fallback to config.AppID (e.g. tests that skip bootstrap).
	if e.config.AppID != "" {
		return warden.WithTenant(ctx, e.config.AppID, e.config.AppID)
	}
	return ctx
}

// ──────────────────────────────────────────────────
// Admin Operations
// ──────────────────────────────────────────────────

// AdminListUsers returns a paginated list of users for the given app.
func (e *Engine) AdminListUsers(ctx context.Context, q *user.Query) (*user.List, error) {
	return e.store.ListUsers(ctx, q)
}

// AdminGetUser returns a user by ID (admin access — no ownership check).
func (e *Engine) AdminGetUser(ctx context.Context, userID id.UserID) (*user.User, error) {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: admin get user: %w", err)
	}
	return u, nil
}

// AdminBanUser bans a user account. Optionally sets ban reason and expiration.
func (e *Engine) AdminBanUser(ctx context.Context, adminID, userID id.UserID, reason string, expiresAt *time.Time) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: admin ban user: %w", err)
	}

	u.Banned = true
	u.BanReason = reason
	u.BanExpires = expiresAt
	u.UpdatedAt = time.Now()

	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: admin ban user: %w", err)
	}

	// A ban is a user update as far as plugins are concerned: agentauth (and
	// anything else watching AfterUserUpdate) needs to see it to revoke
	// standing grants. UpdateMe fires the same event for a self-service edit;
	// this path bypassed it entirely until now, which meant banning a user
	// never actually disarmed the agents acting for them.
	e.plugins.EmitAfterUserUpdate(ctx, u)

	// The ban is persisted; now every live credential goes with it. A
	// failure here is returned so the operator retries rather than
	// believing the person is out while a key still works.
	if err := e.RevokeUserAccess(ctx, userID); err != nil {
		return fmt.Errorf("authsome: admin ban user: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAdminBanUser,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     u.AppID.String(),
		Severity:   hook.SeverityWarning,
		Category:   "admin",
		Metadata:   map[string]string{"reason": reason},
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "admin.user.banned", u.AppID.String(), map[string]string{
		"user_id":  userID.String(),
		"admin_id": adminID.String(),
		"reason":   reason,
	})

	return nil
}

// AdminUnbanUser removes a ban from a user account.
func (e *Engine) AdminUnbanUser(ctx context.Context, adminID, userID id.UserID) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: admin unban user: %w", err)
	}

	u.Banned = false
	u.BanReason = ""
	u.BanExpires = nil
	u.UpdatedAt = time.Now()

	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: admin unban user: %w", err)
	}

	e.plugins.EmitAfterUserUpdate(ctx, u)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAdminUnbanUser,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     u.AppID.String(),
		Category:   "admin",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	e.relayEvent(ctx, "admin.user.unbanned", u.AppID.String(), map[string]string{
		"user_id":  userID.String(),
		"admin_id": adminID.String(),
	})

	return nil
}

// AdminDeleteUser permanently deletes a user and all associated data.
func (e *Engine) AdminDeleteUser(ctx context.Context, adminID, userID id.UserID) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: admin delete user: %w", err)
	}

	appID := u.AppID

	// Deletion is irreversible, so the trail must hold the record before
	// anything is removed. A refused record stops the deletion.
	if err := e.auditCritical(ctx, &hook.Event{
		Action:     hook.ActionAdminDeleteUser,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     appID.String(),
		Category:   "admin",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	}); err != nil {
		return fmt.Errorf("authsome: admin delete user: %w", err)
	}

	// Cascade delete via plugin hooks (MFA, Passkey, OAuth cleanup)
	// An admin deletion erases the same way a self-service deletion does:
	// the row stays, anonymised, so references from audit and organization
	// records keep resolving to a tombstone rather than dangling.
	if err := e.eraseUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: admin delete user: %w", err)
	}

	e.relayEvent(ctx, "admin.user.deleted", appID.String(), map[string]string{
		"user_id":  userID.String(),
		"admin_id": adminID.String(),
	})

	return nil
}

// AdminUpdateUser updates a user's profile fields. Only non-nil pointer fields
// in the updates struct are applied.
func (e *Engine) AdminUpdateUser(ctx context.Context, adminID, userID id.UserID, updates AdminUserUpdates) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: admin update user: %w", err)
	}

	if updates.FirstName != nil {
		u.FirstName = *updates.FirstName
	}
	if updates.LastName != nil {
		u.LastName = *updates.LastName
	}
	if updates.Username != nil {
		newUsername := *updates.Username
		if newUsername != u.Username && newUsername != "" {
			// App-wide by design, matching the signup guard.
			if _, lookupErr := e.store.GetUserByUsername(ctx, u.AppID, id.Nil, newUsername); lookupErr == nil {
				return account.ErrUsernameTaken
			}
		}
		u.Username = newUsername
	}
	if updates.EmailVerified != nil {
		u.EmailVerified = *updates.EmailVerified
	}

	u.UpdatedAt = time.Now()

	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: admin update user: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionUserUpdate,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     u.AppID.String(),
		Category:   "admin",
	})

	return nil
}

// AdminUserUpdates holds optional fields for an admin user update.
type AdminUserUpdates struct {
	FirstName     *string
	LastName      *string
	Username      *string
	EmailVerified *bool
}

// AdminCreateUser creates a new user without going through the signup flow.
// The user is created with the given password (hashed) and email marked as verified.
// It returns ErrDelegatedSession when ctx carries an agent or delegated session.
func (e *Engine) AdminCreateUser(ctx context.Context, adminID id.UserID, appID id.AppID, envID id.EnvironmentID, email, password, firstName, lastName, username string) (*user.User, error) {
	// The caller picks the password, so an agent or delegated session would
	// walk away with a login no grant bounds.
	if err := middleware.RefuseDelegated(ctx); err != nil {
		return nil, err
	}
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, fmt.Errorf("authsome: admin create user: email is required")
	}

	// Validate password
	policy := e.passwordPolicy()
	if err := policy.ValidatePassword(password); err != nil {
		return nil, err
	}

	// Check email uniqueness
	if _, err := e.store.GetUserByAnyEmail(ctx, appID, id.Nil, email); err == nil {
		return nil, account.ErrEmailTaken
	}

	// Check username uniqueness
	if username != "" {
		// App-wide by design, matching the signup guard.
		if _, err := e.store.GetUserByUsername(ctx, appID, id.Nil, username); err == nil {
			return nil, account.ErrUsernameTaken
		}
	}

	// Resolve default environment
	if envID.IsNil() {
		if env, err := e.GetDefaultEnvironment(ctx, appID); err == nil && env != nil {
			envID = env.ID
		}
	}

	// Hash password
	hash, err := e.hashPassword(ctx, password, policy)
	if err != nil {
		return nil, fmt.Errorf("authsome: admin create user: hash password: %w", err)
	}

	now := time.Now()
	u := &user.User{
		ID:            id.NewUserID(),
		AppID:         appID,
		EnvID:         envID,
		Email:         email,
		EmailVerified: true, // admin-created users are pre-verified
		FirstName:     firstName,
		LastName:      lastName,
		Username:      username,
		PasswordHash:  hash,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	if err := e.createUserSeedingEmail(ctx, u, "admin"); err != nil {
		return nil, fmt.Errorf("authsome: admin create user: %w", err)
	}

	// Assign default role
	e.EnsureDefaultRole(ctx, appID, u.ID)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionUserCreate,
		Resource:   hook.ResourceUser,
		ResourceID: u.ID.String(),
		ActorID:    adminID.String(),
		Tenant:     appID.String(),
		Category:   "admin",
	})

	e.relayEvent(ctx, "admin.user.created", appID.String(), map[string]string{
		"user_id":  u.ID.String(),
		"admin_id": adminID.String(),
		"email":    email,
	})

	return u, nil
}

// AdminCopyUserToApp creates a new user record in targetAppID by
// reusing the source user's email, profile fields, and stored password
// hash — so the imported user can authenticate with their original
// password without ever exposing the hash outside the engine. Returns
// account.ErrEmailTaken if the target app already has a user with the
// same email (caller can treat as idempotent), or a wrapped store
// error otherwise.
//
// envID is resolved to the target app's default environment when
// callers pass a zero EnvironmentID.
func (e *Engine) AdminCopyUserToApp(ctx context.Context, adminID, sourceUserID id.UserID, targetAppID id.AppID, envID id.EnvironmentID) (*user.User, error) {
	src, err := e.store.GetUser(ctx, sourceUserID)
	if err != nil {
		return nil, fmt.Errorf("authsome: admin copy user: load source: %w", err)
	}
	if src.PasswordHash == "" {
		return nil, fmt.Errorf("authsome: admin copy user: source has no password hash; passwordless users cannot be copied")
	}

	if src.AppID == targetAppID {
		return nil, fmt.Errorf("authsome: admin copy user: source and target apps are identical")
	}

	if _, err := e.store.GetUserByAnyEmail(ctx, targetAppID, id.Nil, src.Email); err == nil {
		return nil, account.ErrEmailTaken
	}

	if envID.IsNil() {
		if env, envErr := e.GetDefaultEnvironment(ctx, targetAppID); envErr == nil && env != nil {
			envID = env.ID
		}
	}

	now := time.Now()
	dup := &user.User{
		ID:            id.NewUserID(),
		AppID:         targetAppID,
		EnvID:         envID,
		Email:         src.Email,
		EmailVerified: src.EmailVerified,
		FirstName:     src.FirstName,
		LastName:      src.LastName,
		Username:      src.Username,
		Phone:         src.Phone,
		PhoneVerified: src.PhoneVerified,
		PasswordHash:  src.PasswordHash,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	if err := e.createUserSeedingEmail(ctx, dup, "admin"); err != nil {
		return nil, fmt.Errorf("authsome: admin copy user: %w", err)
	}

	e.EnsureDefaultRole(ctx, targetAppID, dup.ID)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAdminCopyUser,
		Resource:   hook.ResourceUser,
		ResourceID: dup.ID.String(),
		ActorID:    adminID.String(),
		Tenant:     targetAppID.String(),
		Category:   "admin",
		Metadata: map[string]string{
			"source_user_id": sourceUserID.String(),
			"source_app_id":  src.AppID.String(),
		},
	})

	e.relayEvent(ctx, "admin.user.copied", targetAppID.String(), map[string]string{
		"user_id":        dup.ID.String(),
		"source_user_id": sourceUserID.String(),
		"source_app_id":  src.AppID.String(),
		"admin_id":       adminID.String(),
		"email":          dup.Email,
	})

	return dup, nil
}

// ──────────────────────────────────────────────────
// Bulk Admin Operations
// ──────────────────────────────────────────────────

// BulkImportResult holds the results of a bulk user import operation.
type BulkImportResult struct {
	Created int         `json:"created"`
	Skipped int         `json:"skipped"`
	Errors  []BulkError `json:"errors,omitempty"`
}

// BulkError records an error for a single item in a bulk operation.
type BulkError struct {
	Index int    `json:"index"`
	Email string `json:"email,omitempty"`
	Error string `json:"error"`
}

// AdminBulkImportUsers creates multiple users in a single operation. Users that
// already exist (duplicate email or username) are skipped. The operation is
// best-effort: individual failures don't abort the entire import.
func (e *Engine) AdminBulkImportUsers(ctx context.Context, adminID id.UserID, users []*user.User) (*BulkImportResult, error) {
	result := &BulkImportResult{}
	policy := e.passwordPolicy()

	for i, u := range users {
		// Validate email is required
		if u.Email == "" {
			result.Errors = append(result.Errors, BulkError{Index: i, Error: "email is required"})
			result.Skipped++
			continue
		}

		// Set defaults
		if u.ID.Prefix() == "" {
			u.ID = id.NewUserID()
		}
		now := time.Now()
		if u.CreatedAt.IsZero() {
			u.CreatedAt = now
		}
		u.UpdatedAt = now

		// Hash password if provided as plaintext (PasswordHash is empty)
		if u.PasswordHash == "" {
			result.Errors = append(result.Errors, BulkError{Index: i, Email: u.Email, Error: "password_hash is required for import"})
			result.Skipped++
			continue
		}

		// Check email uniqueness
		if _, err := e.store.GetUserByAnyEmail(ctx, u.AppID, id.Nil, u.Email); err == nil {
			result.Skipped++
			continue
		}

		// Check username uniqueness
		if u.Username != "" {
			// App-wide by design, matching the signup guard.
			if _, err := e.store.GetUserByUsername(ctx, u.AppID, id.Nil, u.Username); err == nil {
				result.Errors = append(result.Errors, BulkError{Index: i, Email: u.Email, Error: "username already taken"})
				result.Skipped++
				continue
			}
		}

		if err := e.createUserSeedingEmail(ctx, u, "import"); err != nil {
			result.Errors = append(result.Errors, BulkError{Index: i, Email: u.Email, Error: err.Error()})
			result.Skipped++
			continue
		}

		result.Created++
	}

	_ = policy // keep linter happy; available for future validation

	bulkTenant := ""
	if len(users) > 0 {
		bulkTenant = users[0].AppID.String()
	}
	e.hooks.Emit(ctx, &hook.Event{
		Action:   hook.ActionAdminBulkImport,
		Resource: hook.ResourceUser,
		ActorID:  adminID.String(),
		Tenant:   bulkTenant,
		Category: "admin",
		Metadata: map[string]string{
			"created": fmt.Sprintf("%d", result.Created),
			"skipped": fmt.Sprintf("%d", result.Skipped),
		},
	})

	return result, nil
}

// AdminBulkRevokeSessions revokes all sessions for a specific user. Returns
// the number of sessions that were revoked.
func (e *Engine) AdminBulkRevokeSessions(ctx context.Context, adminID, userID id.UserID) (int, error) {
	sessions, err := e.store.ListUserSessions(ctx, userID)
	if err != nil {
		return 0, fmt.Errorf("authsome: bulk revoke sessions: %w", err)
	}

	count := len(sessions)
	if err := e.store.DeleteUserSessions(ctx, userID); err != nil {
		return 0, fmt.Errorf("authsome: bulk revoke sessions: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAdminBulkRevokeSessions,
		Resource:   hook.ResourceSession,
		ResourceID: userID.String(),
		ActorID:    adminID.String(),
		Tenant:     tenantForUser(ctx, e, userID),
		Severity:   hook.SeverityWarning,
		Category:   "admin",
		Metadata: map[string]string{
			"user_id": userID.String(),
			"count":   fmt.Sprintf("%d", count),
		},
	})

	e.relayEvent(ctx, "admin.sessions.bulk_revoked", "", map[string]string{
		"user_id":  userID.String(),
		"admin_id": adminID.String(),
		"count":    fmt.Sprintf("%d", count),
	})

	return count, nil
}

// DeleteAccount performs a self-service account deletion (GDPR right to erasure).
// This soft-deletes the user, revokes all sessions, and fires cascade cleanup via plugin hooks.
func (e *Engine) DeleteAccount(ctx context.Context, userID id.UserID) error {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("authsome: delete account: %w", err)
	}

	// Capture original email before anonymization for notification delivery.
	originalEmail := u.Email
	originalName := u.Name()

	if err := e.eraseUser(ctx, u); err != nil {
		return fmt.Errorf("authsome: delete account: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAccountDeletion,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    userID.String(),
		Tenant:     u.AppID.String(),
		Severity:   hook.SeverityCritical,
		Category:   "account",
		Private: map[string]string{
			"email":     originalEmail,
			"user_name": originalName,
		},
	})

	e.relayEvent(ctx, "user.account_deleted", u.AppID.String(), map[string]string{
		"user_id": userID.String(),
	})

	return nil
}

// eraseUser is the one erasure path. It revokes every delegation the user
// is party to, drops their devices, lets every plugin forget them, ends
// their sessions and API keys, and leaves the user row as an anonymised
// tombstone so references from audit and membership records keep resolving.
func (e *Engine) eraseUser(ctx context.Context, u *user.User) error {
	userID := u.ID
	ref := principal.Ref{Kind: principal.KindUser, ID: userID.String()}
	now := time.Now()
	for _, q := range []*principal.DelegationQuery{
		{AppID: u.AppID, Subject: &ref, ActiveOnly: true, ActiveAsOf: now},
		{AppID: u.AppID, Actor: &ref, ActiveOnly: true, ActiveAsOf: now},
	} {
		delegations, err := e.store.ListDelegations(ctx, q)
		if err != nil {
			return fmt.Errorf("list delegations: %w", err)
		}
		for _, d := range delegations {
			if err := e.store.RevokeDelegation(ctx, d.ID, now); err != nil {
				return fmt.Errorf("revoke delegation %s: %w", d.ID, err)
			}
		}
	}

	if devices, err := e.store.ListUserDevices(ctx, userID); err == nil {
		for _, d := range devices {
			if err := e.store.DeleteDevice(ctx, d.ID); err != nil {
				return fmt.Errorf("delete device %s: %w", d.ID, err)
			}
		}
	}

	if err := e.plugins.EmitBeforeUserDelete(ctx, userID); err != nil {
		return fmt.Errorf("before delete: %w", err)
	}

	if err := e.RevokeUserAccess(ctx, userID); err != nil {
		return fmt.Errorf("revoke access: %w", err)
	}

	u.DeletedAt = &now
	u.Email = "deleted_" + userID.String() + "@deleted.local" // anonymize
	u.FirstName = ""
	u.LastName = ""
	u.Username = ""
	u.DisplayUsername = ""
	u.Image = ""
	u.Phone = ""
	u.PasswordHash = ""
	u.Metadata = nil
	u.UpdatedAt = now
	if err := e.store.UpdateUser(ctx, u); err != nil {
		return fmt.Errorf("anonymise user: %w", err)
	}

	e.plugins.EmitAfterUserDelete(ctx, userID)
	return nil
}

// UserExport is the complete data export for a user (GDPR data portability).
type UserExport struct {
	User     *user.User         `json:"user"`
	Sessions []*session.Session `json:"sessions"`
	Devices  []*device.Device   `json:"devices"`
	Extra    map[string]any     `json:"extra,omitempty"`
}

// ExportUserData returns all data associated with a user for GDPR data portability.
func (e *Engine) ExportUserData(ctx context.Context, userID id.UserID) (*UserExport, error) {
	u, err := e.store.GetUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: export user data: %w", err)
	}

	sessions, err := e.store.ListUserSessions(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: export user data: sessions: %w", err)
	}

	devices, err := e.store.ListUserDevices(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("authsome: export user data: devices: %w", err)
	}

	// Collect plugin-contributed export data.
	extra := e.plugins.CollectExportData(ctx, userID)

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionDataExport,
		Resource:   hook.ResourceUser,
		ResourceID: userID.String(),
		ActorID:    userID.String(),
		Tenant:     u.AppID.String(),
		Category:   "account",
		Private: map[string]string{
			"email":     u.Email,
			"user_name": u.Name(),
		},
	})

	return &UserExport{
		User:     u,
		Sessions: sessions,
		Devices:  devices,
		Extra:    extra,
	}, nil
}

// ──────────────────────────────────────────────────
// Impersonation
// ──────────────────────────────────────────────────

// Impersonate creates a new session for the target user, marked as impersonated
// by the admin. The resulting session behaves as if the target user is signed in,
// but carries the impersonator's identity for audit purposes.
//
// It returns ErrDelegatedSession when ctx carries an agent or delegated
// session. adminID is whatever user the caller resolved, and for an agent
// session that is the delegating admin, so the permission the caller checked
// says nothing about who is really asking.
//
// It returns ErrImpersonationCeiling when the target holds a role or a
// permission adminID does not (see MayActAs). The session evaluates as the
// target alone, so without this it would hand the admin everything the target
// has.
func (e *Engine) Impersonate(ctx context.Context, adminID, targetID id.UserID, opts ...ImpersonateOption) (*user.User, *session.Session, error) {
	if err := middleware.RefuseDelegated(ctx); err != nil {
		return nil, nil, err
	}
	var o impersonateOpts
	for _, apply := range opts {
		apply(&o)
	}

	// Prevent self-impersonation
	if adminID == targetID {
		return nil, nil, fmt.Errorf("authsome: cannot impersonate yourself")
	}

	// Verify target user exists
	u, err := e.store.GetUser(ctx, targetID)
	if err != nil {
		return nil, nil, fmt.Errorf("authsome: impersonate: get target user: %w", err)
	}

	may, err := e.MayActAs(ctx, u.AppID, adminID, targetID)
	if err != nil {
		return nil, nil, fmt.Errorf("authsome: impersonate: compare roles: %w", err)
	}
	if !may {
		return nil, nil, ErrImpersonationCeiling
	}

	// Apply the app's DPoP mandate. This mint does not go through
	// IssueSession, so the central gate never sees it, and an unbound
	// impersonation session would be exempt from proof-of-possession for its
	// whole life on an app that requires it, while acting as another user.
	if o.dpopJKT == "" && e.DPoPModeForApp(ctx, u.AppID) == dpop.ModeRequired {
		return nil, nil, &DPoPRequiredError{}
	}

	// Create an impersonation session (short-lived: 1 hour, non-refreshable)
	cfg := e.sessionConfigForApp(ctx, u.AppID)
	cfg.TokenTTL = 1 * time.Hour
	cfg.RefreshTokenTTL = 1 * time.Hour // same as token — not meant to be refreshed

	// newOpaqueSession, not newSession, for the same reason ExchangeToken
	// uses it: an impersonation session carries an actor chain, and a
	// JWT-format token would leave that chain unread on every request. The
	// concrete loss on a JWT-configured app is the token-exchange endpoint's
	// chained-exchange refusal, which can only see a chain the middleware
	// actually loaded, so an admin could spend an impersonation JWT
	// exchanging for a third party the impersonated user holds a grant over.
	//
	// The thumbprint still has to reach the row: this mint bypasses
	// IssueSession, so an unbound impersonation session on a required-mode
	// app would be exempt from proof-of-possession for its whole life.
	sess, err := e.newOpaqueSession(u.AppID, u.ID, cfg, o.dpopJKT)
	if err != nil {
		return nil, nil, fmt.Errorf("authsome: impersonate: create session: %w", err)
	}

	now := time.Now()
	// Impersonation is a delegation with its own grant kind, so it appears in
	// the same listing and revocation surface as every other way one principal
	// comes to act for another. The one thing that stays special is how it is
	// authorized: Session.AuthzActors returns nil for it, so the admin's own
	// permissions are not intersected in.
	expires := now.Add(cfg.TokenTTL)
	grant := &principal.Delegation{
		ID:        id.NewDelegationID(),
		AppID:     u.AppID,
		Actor:     principal.UserRef(adminID),
		Subject:   principal.UserRef(targetID),
		GrantKind: principal.GrantImpersonation,
		GrantedBy: principal.UserRef(adminID),
		ExpiresAt: &expires,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := e.store.CreateDelegation(ctx, grant); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, nil, fmt.Errorf("authsome: impersonate: an impersonation session for this admin and target is already active and must be stopped first: %w", err)
		}
		return nil, nil, fmt.Errorf("authsome: impersonate: record grant: %w", err)
	}

	sess.SetImpersonatedBy(adminID)
	sess.DelegationID = grant.ID

	// Impersonation is the one action an auditor will always ask about, so
	// the record lands before the session exists; a refused record means no
	// session.
	if err := e.auditCritical(ctx, &hook.Event{
		Action:     hook.ActionImpersonate,
		Resource:   hook.ResourceSession,
		ResourceID: sess.ID.String(),
		ActorID:    adminID.String(),
		Tenant:     u.AppID.String(),
		Category:   "admin",
		Metadata: map[string]string{
			"target_user_id": targetID.String(),
			"delegation_id":  grant.ID.String(),
		},
	}); err != nil {
		_ = e.store.RevokeDelegation(ctx, grant.ID, time.Now()) //nolint:errcheck // best-effort rollback of the grant
		return nil, nil, fmt.Errorf("authsome: impersonate: %w", err)
	}

	if err := e.store.CreateSession(ctx, sess); err != nil {
		return nil, nil, fmt.Errorf("authsome: impersonate: store session: %w", err)
	}

	e.relayEvent(ctx, "admin.impersonate", u.AppID.String(), map[string]string{
		"admin_id":   adminID.String(),
		"target_id":  targetID.String(),
		"session_id": sess.ID.String(),
	})

	return u, sess, nil
}

// StopImpersonation terminates an impersonation session.
func (e *Engine) StopImpersonation(ctx context.Context, sessionID id.SessionID) error {
	sess, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("authsome: stop impersonation: %w", err)
	}

	if sess.ImpersonatedBy().Prefix() == "" {
		return fmt.Errorf("authsome: session is not an impersonation session")
	}

	if err := e.store.DeleteSession(ctx, sessionID); err != nil {
		return fmt.Errorf("authsome: stop impersonation: delete session: %w", err)
	}

	if !sess.DelegationID.IsNil() {
		// Best effort. The session is already gone, so the impersonation has
		// ended whatever happens here, and failing the call would report an
		// unstopped impersonation that has in fact stopped.
		//
		// Uses the engine method, not the store one directly, so this grant
		// revocation goes through the same authorization check and hook
		// emission as every other RevokeDelegation caller. The admin is the
		// grant's own actor, so the check passes.
		if err := e.RevokeDelegation(ctx, sess.AppID, principal.UserRef(sess.ImpersonatedBy()), sess.DelegationID); err != nil {
			e.logger.Warn("authsome: stop impersonation: revoke grant failed",
				log.String("delegation_id", sess.DelegationID.String()),
				log.String("error", err.Error()),
			)
		}
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionImpersonateStop,
		Resource:   hook.ResourceSession,
		ResourceID: sessionID.String(),
		ActorID:    sess.ImpersonatedBy().String(),
		Tenant:     sess.AppID.String(),
		Category:   "admin",
		Metadata: map[string]string{
			"target_user_id": sess.UserID.String(),
		},
	})

	return nil
}

// ──────────────────────────────────────────────────
// App operations
// ──────────────────────────────────────────────────

// GetApp retrieves an app by ID.
func (e *Engine) GetApp(ctx context.Context, appID id.AppID) (*app.App, error) {
	return e.store.GetApp(ctx, appID)
}

// GetAppBySlug retrieves an app by its slug.
func (e *Engine) GetAppBySlug(ctx context.Context, slug string) (*app.App, error) {
	return e.store.GetAppBySlug(ctx, slug)
}

// ListApps returns all apps.
func (e *Engine) ListApps(ctx context.Context) ([]*app.App, error) {
	return e.store.ListApps(ctx)
}

// CreateApp creates a new application with default environments and roles.
func (e *Engine) CreateApp(ctx context.Context, a *app.App) error {
	if a.ID.IsNil() {
		a.ID = id.NewAppID()
	}
	now := time.Now()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = now
	}

	// Generate a publishable key if not provided.
	if a.PublishableKey == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err == nil {
			a.PublishableKey = apikey.PublicKeyMarker(environment.TypeProduction) + hex.EncodeToString(b)
		}
	}

	if err := e.store.CreateApp(ctx, a); err != nil {
		return fmt.Errorf("authsome: create app: %w", err)
	}

	// Bootstrap default environments and roles for the new app.
	if err := e.bootstrapApp(ctx, a.ID); err != nil {
		e.logger.Warn("authsome: bootstrap new app failed",
			log.String("app_id", a.ID.String()),
			log.String("error", err.Error()),
		)
	}

	// Assign the owner role to the creating user (if user context is present).
	if userID, ok := middleware.UserIDFrom(ctx); ok && !userID.IsNil() {
		ownerRole, roleErr := e.GetRoleBySlug(ctx, a.ID, rbac.AppOwnerSlug)
		if roleErr == nil && ownerRole != nil {
			_ = e.AssignUserRole(ctx, a.ID, &rbac.UserRole{ //nolint:errcheck // best-effort role assign
				UserID: userID.String(),
				RoleID: ownerRole.ID,
			})
		}
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAppCreate,
		Resource:   hook.ResourceApp,
		ResourceID: a.ID.String(),
		Metadata:   map[string]string{"app_name": a.Name, "app_slug": a.Slug},
	})

	return nil
}

// UpdateApp updates an existing application.
func (e *Engine) UpdateApp(ctx context.Context, a *app.App) error {
	a.UpdatedAt = time.Now()
	if err := e.store.UpdateApp(ctx, a); err != nil {
		return fmt.Errorf("authsome: update app: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionAppUpdate,
		Resource:   hook.ResourceApp,
		ResourceID: a.ID.String(),
		Metadata:   map[string]string{"app_name": a.Name},
	})

	return nil
}

// ErrPlatformAppProtected is returned when a caller tries to delete the
// platform app. That app hosts the platform owners themselves; removing it
// would cascade to every administrator and cannot be recovered from.
var ErrPlatformAppProtected = errors.New("authsome: the platform app cannot be deleted")

// DeleteApp removes an application.
func (e *Engine) DeleteApp(ctx context.Context, appID id.AppID) error {
	if platform := e.PlatformAppID(); !platform.IsNil() && platform.String() == appID.String() {
		return ErrPlatformAppProtected
	}

	// Removing a tenant cascades to every user and session it owns, so the
	// record must exist before the cascade starts.
	actor := ""
	if uid, ok := middleware.UserIDFrom(ctx); ok {
		actor = uid.String()
	}
	if err := e.auditCritical(ctx, &hook.Event{
		Action:     hook.ActionAppDelete,
		Resource:   hook.ResourceApp,
		ResourceID: appID.String(),
		ActorID:    actor,
		Tenant:     appID.String(),
		Category:   "admin",
	}); err != nil {
		return fmt.Errorf("authsome: delete app: %w", err)
	}

	if err := e.store.DeleteApp(ctx, appID); err != nil {
		return fmt.Errorf("authsome: delete app: %w", err)
	}

	return nil
}

// ──────────────────────────────────────────────────
// Environment operations
// ──────────────────────────────────────────────────

// CreateEnvironment creates a new environment for an app.
func (e *Engine) CreateEnvironment(ctx context.Context, env *environment.Environment) error {
	if env.ID.Prefix() == "" {
		env.ID = id.NewEnvironmentID()
	}
	now := time.Now()
	if env.CreatedAt.IsZero() {
		env.CreatedAt = now
	}
	if env.UpdatedAt.IsZero() {
		env.UpdatedAt = now
	}
	if env.Color == "" {
		env.Color = env.Type.DefaultColor()
	}

	if err := e.store.CreateEnvironment(ctx, env); err != nil {
		return fmt.Errorf("authsome: create environment: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEnvironmentCreate,
		Resource:   hook.ResourceEnvironment,
		ResourceID: env.ID.String(),
		Tenant:     env.AppID.String(),
		Metadata:   map[string]string{"env_type": string(env.Type), "env_slug": env.Slug},
	})

	e.relayEvent(ctx, "environment.created", env.AppID.String(), map[string]string{
		"env_id":   env.ID.String(),
		"env_name": env.Name,
		"env_type": string(env.Type),
	})

	return nil
}

// GetEnvironment retrieves an environment by ID.
func (e *Engine) GetEnvironment(ctx context.Context, envID id.EnvironmentID) (*environment.Environment, error) {
	return e.store.GetEnvironment(ctx, envID)
}

// GetDefaultEnvironment retrieves the default environment for an app.
func (e *Engine) GetDefaultEnvironment(ctx context.Context, appID id.AppID) (*environment.Environment, error) {
	return e.store.GetDefaultEnvironment(ctx, appID)
}

// ListEnvironments returns all environments for an app.
func (e *Engine) ListEnvironments(ctx context.Context, appID id.AppID) ([]*environment.Environment, error) {
	return e.store.ListEnvironments(ctx, appID)
}

// GetEnvironmentBySlug retrieves an environment by app ID and slug.
func (e *Engine) GetEnvironmentBySlug(ctx context.Context, appID id.AppID, slug string) (*environment.Environment, error) {
	return e.store.GetEnvironmentBySlug(ctx, appID, slug)
}

// UpdateEnvironment updates an existing environment.
func (e *Engine) UpdateEnvironment(ctx context.Context, env *environment.Environment) error {
	env.UpdatedAt = time.Now()
	if err := e.store.UpdateEnvironment(ctx, env); err != nil {
		return fmt.Errorf("authsome: update environment: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEnvironmentUpdate,
		Resource:   hook.ResourceEnvironment,
		ResourceID: env.ID.String(),
		Tenant:     env.AppID.String(),
	})

	e.relayEvent(ctx, "environment.updated", env.AppID.String(), map[string]string{
		"env_id":   env.ID.String(),
		"env_name": env.Name,
	})

	return nil
}

// DeleteEnvironment removes an environment.
func (e *Engine) DeleteEnvironment(ctx context.Context, envID id.EnvironmentID) error {
	env, err := e.store.GetEnvironment(ctx, envID)
	if err != nil {
		return fmt.Errorf("authsome: delete environment: %w", err)
	}

	if env.IsDefault {
		return fmt.Errorf("authsome: cannot delete the default environment")
	}

	if err := e.store.DeleteEnvironment(ctx, envID); err != nil {
		return fmt.Errorf("authsome: delete environment: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEnvironmentDelete,
		Resource:   hook.ResourceEnvironment,
		ResourceID: envID.String(),
		Tenant:     env.AppID.String(),
	})

	e.relayEvent(ctx, "environment.deleted", env.AppID.String(), map[string]string{
		"env_id":   envID.String(),
		"env_name": env.Name,
	})

	return nil
}

// SetDefaultEnvironment sets an environment as the default for its app.
func (e *Engine) SetDefaultEnvironment(ctx context.Context, appID id.AppID, envID id.EnvironmentID) error {
	if err := e.store.SetDefaultEnvironment(ctx, appID, envID); err != nil {
		return fmt.Errorf("authsome: set default environment: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEnvironmentUpdate,
		Resource:   hook.ResourceEnvironment,
		ResourceID: envID.String(),
		Tenant:     appID.String(),
		Metadata:   map[string]string{"is_default": "true"},
	})

	return nil
}

// CloneEnvironment clones an environment's config and structure (roles,
// permissions, webhooks) into a new environment. User data is NOT cloned.
func (e *Engine) CloneEnvironment(ctx context.Context, req environment.CloneRequest) (*environment.CloneResult, error) {
	adapter := &storeCloneAdapter{store: e.store, rbacStore: e.rbacStore(), engine: e}
	cloner := environment.NewCloner(e.store, adapter, adapter)

	result, err := cloner.Clone(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("authsome: clone environment: %w", err)
	}

	e.hooks.Emit(ctx, &hook.Event{
		Action:     hook.ActionEnvironmentClone,
		Resource:   hook.ResourceEnvironment,
		ResourceID: result.Environment.ID.String(),
		Tenant:     result.Environment.AppID.String(),
		Metadata: map[string]string{
			"source_env_id": req.SourceEnvID.String(),
			"env_type":      string(req.Type),
			"env_slug":      req.Slug,
			"roles_cloned":  fmt.Sprintf("%d", result.RolesCloned),
		},
	})

	e.relayEvent(ctx, "environment.cloned", result.Environment.AppID.String(), map[string]string{
		"env_id":        result.Environment.ID.String(),
		"env_name":      result.Environment.Name,
		"source_env_id": req.SourceEnvID.String(),
	})

	return result, nil
}

// storeCloneAdapter bridges the store.Store and rbac.Store interfaces to the
// environment.CloneSource and environment.CloneTarget interfaces.
type storeCloneAdapter struct {
	store     store.Store
	rbacStore rbac.Store
	engine    *Engine
}

func (a *storeCloneAdapter) ListRolesForClone(ctx context.Context, appID id.AppID, envID id.EnvironmentID) ([]*environment.RoleForClone, error) {
	roles, err := a.rbacStore.ListRoles(ctx, appID.String())
	if err != nil {
		return nil, err
	}
	var out []*environment.RoleForClone
	for _, r := range roles {
		if r.EnvID != envID.String() {
			continue
		}
		out = append(out, &environment.RoleForClone{
			ID:          r.ID,
			AppID:       r.AppID,
			EnvID:       r.EnvID,
			ParentID:    r.ParentID,
			Name:        r.Name,
			Slug:        r.Slug,
			Description: r.Description,
		})
	}
	return out, nil
}

func (a *storeCloneAdapter) ListPermissionsForClone(ctx context.Context, appID, roleID string) ([]*environment.PermissionForClone, error) {
	perms, err := a.rbacStore.ListRolePermissions(ctx, appID, roleID)
	if err != nil {
		return nil, err
	}
	out := make([]*environment.PermissionForClone, len(perms))
	for i, p := range perms {
		out[i] = &environment.PermissionForClone{
			ID:       p.ID,
			RoleID:   p.RoleID,
			Action:   p.Action,
			Resource: p.Resource,
		}
	}
	return out, nil
}

func (a *storeCloneAdapter) ListWebhooksForClone(ctx context.Context, appID id.AppID, envID id.EnvironmentID) ([]*environment.WebhookForClone, error) {
	hooks, err := a.store.ListWebhooks(ctx, appID)
	if err != nil {
		return nil, err
	}
	var out []*environment.WebhookForClone
	for _, wh := range hooks {
		if wh.EnvID != envID {
			continue
		}
		out = append(out, &environment.WebhookForClone{
			ID:     wh.ID.String(),
			AppID:  wh.AppID.String(),
			EnvID:  wh.EnvID.String(),
			URL:    wh.URL,
			Events: wh.Events,
			Secret: wh.Secret,
			Active: wh.Active,
		})
	}
	return out, nil
}

func (a *storeCloneAdapter) CreateClonedRole(ctx context.Context, r *environment.RoleForClone) error {
	now := time.Now()
	return a.rbacStore.CreateRole(ctx, &rbac.Role{
		ID:          r.ID,
		AppID:       r.AppID,
		EnvID:       r.EnvID,
		ParentID:    r.ParentID,
		Name:        r.Name,
		Slug:        r.Slug,
		Description: r.Description,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
}

func (a *storeCloneAdapter) CreateClonedPermission(ctx context.Context, p *environment.PermissionForClone) error {
	return a.rbacStore.AddPermission(ctx, p.AppID, &rbac.Permission{
		ID:       p.ID,
		RoleID:   p.RoleID,
		Action:   p.Action,
		Resource: p.Resource,
	})
}

// CreateClonedWebhook registers the clone as a Relay endpoint of its own.
// A secret can only be shown once and a clone has nowhere to show it, so
// the clone gets a fresh secret and starts disabled: an operator rotates
// the secret, hands it to the receiver, and enables the webhook. Without an
// endpoint relay, or when the receiver refuses the test delivery, the
// webhook is skipped with a warning rather than failing the whole clone.
func (a *storeCloneAdapter) CreateClonedWebhook(ctx context.Context, w *environment.WebhookForClone) error {
	now := time.Now()
	clone := &webhook.Webhook{
		ID:        id.MustParse(w.ID),
		AppID:     id.MustParse(w.AppID),
		EnvID:     id.MustParse(w.EnvID),
		URL:       w.URL,
		Events:    w.Events,
		Active:    false,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := a.engine.CreateWebhook(ctx, clone); err != nil {
		a.engine.logger.Warn("authsome: cloned webhook skipped",
			log.String("url", w.URL),
			log.String("error", err.Error()),
		)
		return nil
	}
	return nil
}

// Verify storeCloneAdapter implements both interfaces.
var (
	_ environment.CloneSource = (*storeCloneAdapter)(nil)
	_ environment.CloneTarget = (*storeCloneAdapter)(nil)
)

// ──────────────────────────────────────────────────
// Internal helpers
// ──────────────────────────────────────────────────

func (e *Engine) relayEvent(ctx context.Context, eventType, tenantID string, data map[string]string) {
	if e.relay == nil {
		return
	}
	if err := e.relay.Send(ctx, &bridge.WebhookEvent{
		Type:     eventType,
		TenantID: tenantID,
		Data:     data,
	}); err != nil {
		e.logger.Warn("authsome: relay event failed",
			log.String("type", eventType),
			log.String("error", err.Error()),
		)
	}
}

// createUserSeedingEmail creates a user and, when it has an email, seeds the
// primary authsome_user_emails row in the same step. Recording the address in
// the email table lets social/SSO sign-ins later link to this account by email
// and enforces cross-account email uniqueness. Users without an email (e.g.
// phone-only signups) are created plainly.
func (e *Engine) createUserSeedingEmail(ctx context.Context, u *user.User, source string) error {
	if u.Email == "" {
		return e.store.CreateUser(ctx, u)
	}
	return e.store.CreateUserWithPrimaryEmail(ctx, u, user.NewPrimaryEmail(u, source))
}
