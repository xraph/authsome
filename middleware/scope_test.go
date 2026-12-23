package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xraph/forge"
	log "github.com/xraph/go-utils/log"

	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/middleware"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/user"
)

// An OAuth2-issued session reaches a handler only through a route tagged
// with RequireScope, and only when it holds the scopes the route names.

func oauthMiddlewareFixture(t *testing.T, sess *session.Session) forge.Router {
	t.Helper()
	resolveSession := func(_ context.Context, _ string) (*session.Session, error) { return sess, nil }
	resolveUser := func(_ context.Context, _ string) (*user.User, error) {
		return &user.User{ID: sess.UserID, AppID: sess.AppID, Email: "oauth@example.com"}, nil
	}
	router := forge.NewRouter()
	router.Use(middleware.AuthMiddleware(resolveSession, resolveUser, log.NewNoopLogger()))
	whoami := func(ctx forge.Context) error {
		if _, ok := middleware.SessionFrom(ctx.Context()); !ok {
			return ctx.NoContent(http.StatusUnauthorized)
		}
		if _, ok := middleware.UserIDFrom(ctx.Context()); !ok {
			return ctx.NoContent(http.StatusUnauthorized)
		}
		return ctx.NoContent(http.StatusOK)
	}
	require.NoError(t, router.GET("/untagged", whoami))
	require.NoError(t, router.GET("/any", whoami, forge.WithMiddleware(middleware.RequireScope())))
	require.NoError(t, router.GET("/read", whoami, forge.WithMiddleware(middleware.RequireScope("read"))))
	require.NoError(t, router.GET("/admin", whoami, forge.WithMiddleware(middleware.RequireScope("read", "admin"))))
	return router
}

func get(router forge.Router, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestRequireScope_ParksOAuthSessionsUntilARouteAdmitsThem(t *testing.T) {
	sess := &session.Session{ID: id.NewSessionID(), AppID: id.NewAppID(), UserID: id.NewUserID(), Token: "tok", ClientID: "acme", Scopes: []string{"read"}}
	router := oauthMiddlewareFixture(t, sess)

	assert.Equal(t, http.StatusUnauthorized, get(router, "/untagged").Code, "an untagged route never sees an OAuth2 session")
	assert.Equal(t, http.StatusOK, get(router, "/any").Code, "a route that accepts any OAuth2 token admits it")
	assert.Equal(t, http.StatusOK, get(router, "/read").Code, "a held scope admits the session with its user")
	admin := get(router, "/admin")
	assert.Equal(t, http.StatusForbidden, admin.Code, "a missing scope is refused")
	assert.Contains(t, admin.Header().Get("WWW-Authenticate"), "insufficient_scope")
}

func TestRequireScope_OrdinarySessionsAreUntouched(t *testing.T) {
	sess := &session.Session{ID: id.NewSessionID(), AppID: id.NewAppID(), UserID: id.NewUserID(), Token: "tok"}
	router := oauthMiddlewareFixture(t, sess)
	assert.Equal(t, http.StatusOK, get(router, "/untagged").Code, "a login session is installed as before")
	assert.Equal(t, http.StatusOK, get(router, "/admin").Code, "RequireScope does not gate login sessions; the route's own rules do")
}

// A group and a route in it can each name scopes. The first RequireScope
// admits the session, and the second still has to check its own.
func TestRequireScope_EveryOneOnTheRouteIsChecked(t *testing.T) {
	sess := &session.Session{ID: id.NewSessionID(), AppID: id.NewAppID(), UserID: id.NewUserID(), Token: "tok", ClientID: "acme", Scopes: []string{"read"}}
	router := oauthMiddlewareFixture(t, sess)
	whoami := func(ctx forge.Context) error { return ctx.NoContent(http.StatusOK) }
	g := router.Group("/g", forge.WithGroupMiddleware(middleware.RequireScope("read")))
	require.NoError(t, g.GET("/read", whoami, forge.WithMiddleware(middleware.RequireScope("read"))))
	require.NoError(t, g.GET("/admin", whoami, forge.WithMiddleware(middleware.RequireScope("admin"))))

	assert.Equal(t, http.StatusOK, get(router, "/g/read").Code)
	admin := get(router, "/g/admin")
	assert.Equal(t, http.StatusForbidden, admin.Code, "the group admitted the token, and the route's own scope is missing")
	assert.Contains(t, admin.Header().Get("WWW-Authenticate"), "insufficient_scope")
}

func TestOAuthSessionAdmitted(t *testing.T) {
	sess := &session.Session{ID: id.NewSessionID(), AppID: id.NewAppID(), UserID: id.NewUserID(), Token: "tok", ClientID: "acme", Scopes: []string{"read"}}
	router := oauthMiddlewareFixture(t, sess)
	ask := func(asked *session.Session, want bool) forge.Handler {
		return func(ctx forge.Context) error {
			assert.Equal(t, want, middleware.OAuthSessionAdmitted(ctx.Context(), asked), "%s", ctx.Request().URL.Path)
			return ctx.NoContent(http.StatusOK)
		}
	}
	read := forge.WithMiddleware(middleware.RequireScope("read"))
	other := &session.Session{ID: id.NewSessionID(), ClientID: "acme"}
	require.NoError(t, router.GET("/parked", ask(sess, false)))
	require.NoError(t, router.GET("/admitted", ask(sess, true), read))
	require.NoError(t, router.GET("/another-session", ask(other, false), read))
	require.NoError(t, router.GET("/no-id", ask(&session.Session{ClientID: "acme"}, false), read))
	require.NoError(t, router.GET("/own", ask(&session.Session{ID: id.NewSessionID()}, true)))
	require.NoError(t, router.GET("/none", ask(nil, false)))
	for _, path := range []string{"/parked", "/admitted", "/another-session", "/no-id", "/own", "/none"} {
		assert.Equal(t, http.StatusOK, get(router, path).Code)
	}
}
