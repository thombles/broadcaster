package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUsersAuthenticate(t *testing.T) {
	setupServerGlobals(t)
	if err := users.CreateUser("alice", "secret", false); err != nil {
		t.Fatal(err)
	}

	if _, err := users.Authenticate("alice", "secret"); err != nil {
		t.Errorf("valid credentials rejected: %v", err)
	}
	if _, err := users.Authenticate("alice", "wrong"); err == nil {
		t.Error("wrong password accepted")
	}
	if _, err := users.Authenticate("bob", "secret"); err == nil {
		t.Error("unknown user accepted")
	}
}

func TestCreateUserValidation(t *testing.T) {
	setupServerGlobals(t)
	if err := users.CreateUser("alice", "", false); err == nil {
		t.Error("empty password accepted")
	}
	if err := users.CreateUser("alice", "secret", false); err != nil {
		t.Fatal(err)
	}
	if err := users.CreateUser("alice", "other", false); err == nil {
		t.Error("duplicate username accepted")
	}
}

func TestUpdatePassword(t *testing.T) {
	setupServerGlobals(t)
	if err := users.CreateUser("alice", "old", false); err != nil {
		t.Fatal(err)
	}

	if err := users.UpdatePassword("alice", "wrong", "new"); err == nil {
		t.Error("wrong old password accepted")
	}
	if err := users.UpdatePassword("alice", "old", ""); err == nil {
		t.Error("empty new password accepted")
	}
	if err := users.UpdatePassword("alice", "old", "new"); err != nil {
		t.Fatalf("valid password change rejected: %v", err)
	}
	if _, err := users.Authenticate("alice", "new"); err != nil {
		t.Error("new password does not authenticate")
	}
	if _, err := users.Authenticate("alice", "old"); err == nil {
		t.Error("old password still authenticates")
	}
}

// sessionCookie creates a user and a session, returning the session token.
func sessionCookie(t *testing.T, username string, isAdmin bool) string {
	t.Helper()
	if err := users.CreateUser(username, "pw", isAdmin); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	createSessionCookie(rec, username)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "broadcast_session" {
			return c.Value
		}
	}
	t.Fatal("no session cookie set")
	return ""
}

func requestWithSession(token string) *http.Request {
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "broadcast_session", Value: token})
	return req
}

func TestSessionRoundTrip(t *testing.T) {
	setupServerGlobals(t)
	token := sessionCookie(t, "alice", false)

	user, err := currentUser(nil, requestWithSession(token))
	if err != nil {
		t.Fatalf("valid session rejected: %v", err)
	}
	if user.Username != "alice" {
		t.Errorf("Username = %q, want alice", user.Username)
	}

	if _, err := currentUser(nil, httptest.NewRequest("GET", "/", nil)); err == nil {
		t.Error("request without cookie accepted")
	}
	if _, err := currentUser(nil, requestWithSession("bogus")); err == nil {
		t.Error("unknown session token accepted")
	}

	// An expired session must not authenticate.
	db.InsertSession("alice", "expired", time.Now().Add(-time.Hour))
	if _, err := currentUser(nil, requestWithSession("expired")); err == nil {
		t.Error("expired session accepted")
	}
}

func TestClearSessionCookie(t *testing.T) {
	rec := httptest.NewRecorder()
	clearSessionCookie(rec)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "broadcast_session" && c.MaxAge < 0 {
			return
		}
	}
	t.Error("clearSessionCookie did not expire the cookie")
}

func TestInitDatabasePurgesExpiredSessions(t *testing.T) {
	// Reopening the database runs the startup purge: expired sessions are
	// deleted, valid ones kept. (Regression test: the old SQL comparison
	// against CURRENT_TIMESTAMP never matched RFC3339-formatted expiry
	// values, so nothing was ever purged and no session ever expired.)
	config.SqliteDB = filepath.Join(t.TempDir(), "test.db")
	InitDatabase()
	db.InsertSession("alice", "expired", time.Now().Add(-time.Hour))
	db.InsertSession("alice", "valid", time.Now().Add(time.Hour))
	db.CloseDatabase()

	InitDatabase()
	defer db.CloseDatabase()

	var n int
	if err := db.sqldb.QueryRow("SELECT COUNT(*) FROM sessions WHERE token = 'expired'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("expired session was not purged at startup")
	}
	if err := db.sqldb.QueryRow("SELECT COUNT(*) FROM sessions WHERE token = 'valid'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Error("valid session was purged")
	}
}

func TestAuthMiddleware(t *testing.T) {
	setupServerGlobals(t)
	userToken := sessionCookie(t, "alice", false)
	adminToken := sessionCookie(t, "admin", true)

	var called bool
	handler := func(w http.ResponseWriter, r *http.Request, u User) {
		called = true
		w.WriteHeader(http.StatusOK)
	}

	cases := []struct {
		name         string
		middleware   AuthMiddleware
		token        string
		wantCalled   bool
		wantRedirect bool
	}{
		{"no cookie, user route", requireUser(handler), "", false, true},
		{"valid user, user route", requireUser(handler), userToken, true, false},
		{"valid user, admin route", requireAdmin(handler), userToken, false, true},
		{"valid admin, admin route", requireAdmin(handler), adminToken, true, false},
		{"bogus token, user route", requireUser(handler), "bogus", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest("GET", "/", nil)
			if tc.token != "" {
				req.AddCookie(&http.Cookie{Name: "broadcast_session", Value: tc.token})
			}
			rec := httptest.NewRecorder()
			tc.middleware.ServeHTTP(rec, req)
			if called != tc.wantCalled {
				t.Errorf("handler called = %v, want %v", called, tc.wantCalled)
			}
			if tc.wantRedirect {
				if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
					t.Errorf("status = %d Location = %q, want 302 to /login", rec.Code, rec.Header().Get("Location"))
				}
			} else if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
		})
	}
}

func TestLogInPage(t *testing.T) {
	setupServerGlobals(t)
	if err := users.CreateUser("alice", "secret", false); err != nil {
		t.Fatal(err)
	}

	// Wrong credentials render the login page with an error.
	form := url.Values{"username": {"alice"}, "password": {"wrong"}}
	rec := httptest.NewRecorder()
	logInPage(rec, postForm("/login", form))
	if !strings.Contains(rec.Body.String(), "Incorrect login") {
		t.Error("wrong credentials did not render an error")
	}

	// Correct credentials redirect and set a session cookie.
	form.Set("password", "secret")
	rec = httptest.NewRecorder()
	logInPage(rec, postForm("/login", form))
	if rec.Code != http.StatusFound {
		t.Errorf("status = %d, want 302", rec.Code)
	}
	found := false
	for _, c := range rec.Result().Cookies() {
		if c.Name == "broadcast_session" && c.Value != "" {
			found = true
		}
	}
	if !found {
		t.Error("no session cookie set on successful login")
	}
}
