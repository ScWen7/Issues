package httpapi_test

import (
	"bytes"
	"context"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/httpapi"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/repo/pgtest"
)

func authCall(t *testing.T, srv http.Handler, method, path string, body any, cookie *http.Cookie, expected int) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != expected {
		t.Fatalf("%s %s status = %d, want %d: %s", method, path, rec.Code, expected, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "passwordHash") || strings.Contains(rec.Body.String(), "pbkdf2_sha256") {
		t.Fatal("response exposed password hash")
	}
	return rec
}

func authUser(t *testing.T, rec *httptest.ResponseRecorder) domain.User {
	t.Helper()
	var payload struct {
		User domain.User `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.User.ID == "" {
		t.Fatal("missing response user")
	}
	return payload.User
}

func authCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "ap_session" {
			return cookie
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

func authSetup(t *testing.T, srv http.Handler) (domain.User, *http.Cookie) {
	t.Helper()
	rec := authCall(t, srv, http.MethodPost, "/api/auth/setup", map[string]string{
		"username": "owner", "displayName": "产品 A", "password": "initial-test-password",
	}, nil, http.StatusCreated)
	return authUser(t, rec), authCookie(t, rec)
}

func authTokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func TestAuthAccountLifecycle(t *testing.T) {
	store := pgtest.Open(t)
	srv := httpapi.NewServer(store, nil, nil, nil)
	ctx := context.Background()

	rec := authCall(t, srv, http.MethodGet, "/api/auth/status", nil, nil, http.StatusOK)
	var status struct {
		SetupRequired bool         `json:"setupRequired"`
		Authenticated bool         `json:"authenticated"`
		User          *domain.User `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.SetupRequired || status.Authenticated || status.User != nil {
		t.Fatalf("unexpected initial auth status: %+v", status)
	}
	authCall(t, srv, http.MethodGet, "/api/projects", nil, nil, http.StatusOK)
	authCall(t, srv, http.MethodGet, "/api/auth/me", nil, nil, http.StatusUnauthorized)

	owner, cookie := authSetup(t, srv)
	if owner.Role != domain.UserRoleAdmin || owner.DisplayName != "产品 A" {
		t.Fatalf("unexpected first user: %+v", owner)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.MaxAge != 14*24*3600 || cookie.Secure {
		t.Fatal("session cookie properties differ from contract")
	}
	token, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil || len(token) != 32 {
		t.Fatal("session token must contain 32 random bytes")
	}
	sess, err := store.GetUserSession(ctx, authTokenHash(cookie.Value))
	if err != nil || sess.UserID != owner.ID || time.Until(sess.ExpiresAt) < 13*24*time.Hour {
		t.Fatalf("session was not persisted correctly: %v", err)
	}
	if _, err := store.GetUserSession(ctx, cookie.Value); !errors.Is(err, repo.ErrNotFound) {
		t.Fatal("database should use token hash as the session key")
	}
	stored, err := store.GetUser(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(stored.PasswordHash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" || parts[1] != "210000" {
		t.Fatal("password hash format differs from contract")
	}
	salt, saltErr := base64.StdEncoding.DecodeString(parts[2])
	want, keyErr := base64.StdEncoding.DecodeString(parts[3])
	if saltErr != nil || keyErr != nil || len(salt) != 16 || len(want) != 32 {
		t.Fatal("password salt or derived key length differs from contract")
	}
	got, err := pbkdf2.Key(sha256.New, "initial-test-password", salt, 210000, 32)
	if err != nil || subtle.ConstantTimeCompare(want, got) != 1 {
		t.Fatal("password hash does not verify")
	}
	authCall(t, srv, http.MethodPost, "/api/auth/setup", map[string]string{}, nil, http.StatusConflict)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, nil, http.StatusUnauthorized)
	authCall(t, srv, http.MethodGet, "/api/health", nil, nil, http.StatusOK)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, cookie, http.StatusOK)
	authCall(t, srv, http.MethodGet, "/api/auth/me", nil, cookie, http.StatusOK)
	rec = authCall(t, srv, http.MethodGet, "/api/auth/status", nil, cookie, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.SetupRequired || !status.Authenticated || status.User == nil || status.User.ID != owner.ID {
		t.Fatalf("unexpected authenticated status: %+v", status)
	}

	if err := store.TouchUserSession(ctx, sess.TokenHash, time.Now().Add(-6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	authCall(t, srv, http.MethodGet, "/api/projects", nil, cookie, http.StatusOK)
	touched, err := store.GetUserSession(ctx, sess.TokenHash)
	if err != nil || time.Since(touched.LastSeenAt) > time.Minute {
		t.Fatalf("last-seen refresh failed: %v", err)
	}

	authCall(t, srv, http.MethodPost, "/api/auth/password", map[string]string{"currentPassword": "wrong-password", "newPassword": "new-test-password"}, cookie, http.StatusUnauthorized)
	authCall(t, srv, http.MethodPost, "/api/auth/password", map[string]string{"currentPassword": "initial-test-password", "newPassword": "short"}, cookie, http.StatusBadRequest)
	authCall(t, srv, http.MethodPost, "/api/auth/password", map[string]string{"currentPassword": "initial-test-password", "newPassword": "new-test-password"}, cookie, http.StatusOK)
	authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "owner", "password": "initial-test-password"}, nil, http.StatusUnauthorized)
	rec = authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "OWNER", "password": "new-test-password"}, nil, http.StatusOK)
	loginCookie := authCookie(t, rec)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, loginCookie, http.StatusOK)
	rec = authCall(t, srv, http.MethodPost, "/api/auth/logout", nil, loginCookie, http.StatusOK)
	if authCookie(t, rec).MaxAge >= 0 {
		t.Fatal("logout must clear the cookie")
	}
	authCall(t, srv, http.MethodGet, "/api/projects", nil, loginCookie, http.StatusUnauthorized)
	if _, err := store.GetUserSession(ctx, authTokenHash(loginCookie.Value)); !errors.Is(err, repo.ErrNotFound) {
		t.Fatal("logout must delete the database session")
	}

	expiredToken := "expired-test-token"
	if err := store.CreateUserSession(ctx, domain.UserSession{TokenHash: authTokenHash(expiredToken), UserID: owner.ID, ExpiresAt: time.Now().Add(-time.Second), CreatedAt: time.Now().Add(-24 * time.Hour), LastSeenAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	authCall(t, srv, http.MethodGet, "/api/projects", nil, &http.Cookie{Name: "ap_session", Value: expiredToken}, http.StatusUnauthorized)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, &http.Cookie{Name: "ap_session", Value: "unknown-token"}, http.StatusUnauthorized)

	for _, forwarded := range []bool{false, true} {
		url := "https://example.test/api/auth/login"
		if forwarded {
			url = "http://example.test/api/auth/login"
		}
		req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(`{"username":"owner","password":"new-test-password"}`))
		if forwarded {
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !authCookie(t, rec).Secure {
			t.Fatal("HTTPS and forwarded HTTPS must set Secure session cookies")
		}
	}
}

func TestAuthMemberManagement(t *testing.T) {
	store := pgtest.Open(t)
	srv := httpapi.NewServer(store, nil, nil, nil)
	ctx := context.Background()
	owner, adminCookie := authSetup(t, srv)
	memberBody := map[string]string{
		"username": "engineer", "displayName": "研发 B", "email": "engineer@example.test",
		"role": "member", "title": "后端", "password": "member-test-password",
	}
	member := authUser(t, authCall(t, srv, http.MethodPost, "/api/users", memberBody, adminCookie, http.StatusCreated))
	authCall(t, srv, http.MethodPost, "/api/users", memberBody, adminCookie, http.StatusConflict)
	memberBody["username"] = "ENGINEER"
	authCall(t, srv, http.MethodPost, "/api/users", memberBody, adminCookie, http.StatusConflict)
	rec := authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "engineer", "password": "member-test-password"}, nil, http.StatusOK)
	memberCookie := authCookie(t, rec)
	rec = authCall(t, srv, http.MethodGet, "/api/users", nil, memberCookie, http.StatusOK)
	var list struct {
		Users []domain.User `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Users) != 2 {
		t.Fatalf("member list failed: %v", err)
	}
	authCall(t, srv, http.MethodPost, "/api/users", memberBody, memberCookie, http.StatusForbidden)
	authCall(t, srv, http.MethodPatch, "/api/users/"+owner.ID, map[string]string{"title": "管理员"}, memberCookie, http.StatusForbidden)
	authCall(t, srv, http.MethodPatch, "/api/users/"+owner.ID, map[string]bool{"disabled": true}, adminCookie, http.StatusConflict)
	authCall(t, srv, http.MethodPatch, "/api/users/"+owner.ID, map[string]string{"role": "member"}, adminCookie, http.StatusConflict)
	stored, err := store.GetUser(ctx, owner.ID)
	if err != nil || stored.Disabled || stored.Role != domain.UserRoleAdmin {
		t.Fatal("rejected administrator changes must preserve the account")
	}

	authCall(t, srv, http.MethodPatch, "/api/users/"+member.ID, map[string]any{"displayName": "研发 B 新", "title": "研发负责人", "disabled": true}, adminCookie, http.StatusOK)
	if _, err := store.GetUserSession(ctx, authTokenHash(memberCookie.Value)); !errors.Is(err, repo.ErrNotFound) {
		t.Fatal("disabling a member must delete their sessions immediately")
	}
	authCall(t, srv, http.MethodGet, "/api/projects", nil, memberCookie, http.StatusUnauthorized)
	authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "engineer", "password": "member-test-password"}, nil, http.StatusUnauthorized)
	authCall(t, srv, http.MethodPatch, "/api/users/"+member.ID, map[string]any{"disabled": false, "password": "reset-test-password", "email": "new@example.test"}, adminCookie, http.StatusOK)
	authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "engineer", "password": "member-test-password"}, nil, http.StatusUnauthorized)
	rec = authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "engineer", "password": "reset-test-password"}, nil, http.StatusOK)
	if u := authUser(t, rec); u.DisplayName != "研发 B 新" || u.Email != "new@example.test" || u.Title != "研发负责人" {
		t.Fatalf("profile patch was not persisted: %+v", u)
	}
	// Once another enabled admin exists, the original admin can be disabled.
	authCall(t, srv, http.MethodPatch, "/api/users/"+member.ID, map[string]string{"role": "admin"}, adminCookie, http.StatusOK)
	authCall(t, srv, http.MethodPatch, "/api/users/"+owner.ID, map[string]bool{"disabled": true}, adminCookie, http.StatusOK)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, adminCookie, http.StatusUnauthorized)
}

func TestAuthInputValidationAndUninitializedUsers(t *testing.T) {
	store := pgtest.Open(t)
	srv := httpapi.NewServer(store, nil, nil, nil)
	for _, body := range []map[string]string{
		{"username": "a", "displayName": "A", "password": "test-password"},
		{"username": "bad user", "displayName": "A", "password": "test-password"},
		{"username": "valid", "displayName": " ", "password": "test-password"},
		{"username": "valid", "displayName": "A", "password": "short"},
	} {
		authCall(t, srv, http.MethodPost, "/api/auth/setup", body, nil, http.StatusBadRequest)
	}
	authCall(t, srv, http.MethodPost, "/api/users", map[string]string{"username": "first", "displayName": "A", "role": "invalid", "password": "test-password"}, nil, http.StatusBadRequest)
	rec := authCall(t, srv, http.MethodPost, "/api/users", map[string]string{"username": "first", "displayName": "A", "role": "admin", "password": "test-password"}, nil, http.StatusCreated)
	first := authUser(t, rec)
	authCall(t, srv, http.MethodGet, "/api/projects", nil, nil, http.StatusUnauthorized)
	rec = authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{"username": "first", "password": "test-password"}, nil, http.StatusOK)
	cookie := authCookie(t, rec)
	for _, body := range []map[string]string{
		{"displayName": " "}, {"role": "invalid"}, {"password": "short"},
	} {
		authCall(t, srv, http.MethodPatch, "/api/users/"+first.ID, body, cookie, http.StatusBadRequest)
	}
	authCall(t, srv, http.MethodPatch, "/api/users/missing", map[string]string{"title": "研发"}, cookie, http.StatusNotFound)
}

func TestAuthConcurrentAccountInvariants(t *testing.T) {
	t.Run("login during disable", func(t *testing.T) {
		store := pgtest.Open(t)
		srv := httpapi.NewServer(store, nil, nil, nil)
		_, ownerCookie := authSetup(t, srv)
		member := authUser(t, authCall(t, srv, http.MethodPost, "/api/users", map[string]string{
			"username": "engineer", "displayName": "B", "password": "test-password",
		}, ownerCookie, http.StatusCreated))
		start := make(chan struct{})
		loginDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			<-start
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"engineer","password":"test-password"}`)))
			loginDone <- rec
		}()
		close(start)
		authCall(t, srv, http.MethodPatch, "/api/users/"+member.ID, map[string]bool{"disabled": true}, ownerCookie, http.StatusOK)
		rec := <-loginDone
		if rec.Code != http.StatusOK && rec.Code != http.StatusUnauthorized {
			t.Fatalf("concurrent login status = %d", rec.Code)
		}
		if rec.Code == http.StatusOK {
			cookie := authCookie(t, rec)
			if _, err := store.GetUserSession(context.Background(), authTokenHash(cookie.Value)); !errors.Is(err, repo.ErrNotFound) {
				t.Fatal("login concurrent with disable left a session")
			}
			authCall(t, srv, http.MethodPatch, "/api/users/"+member.ID, map[string]bool{"disabled": false}, ownerCookie, http.StatusOK)
			authCall(t, srv, http.MethodGet, "/api/projects", nil, cookie, http.StatusUnauthorized)
		}
	})
	t.Run("first setup across servers", func(t *testing.T) {
		store := pgtest.Open(t)
		servers := []*httpapi.Server{
			httpapi.NewServer(store, nil, nil, nil),
			httpapi.NewServer(store, nil, nil, nil),
		}
		bodies := []string{
			`{"username":"first","displayName":"A","password":"test-password"}`,
			`{"username":"second","displayName":"B","password":"test-password"}`,
		}
		start := make(chan struct{})
		codes := make(chan int, 2)
		for i, server := range servers {
			go func() {
				<-start
				rec := httptest.NewRecorder()
				server.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(bodies[i])))
				codes <- rec.Code
			}()
		}
		close(start)
		counts := map[int]int{<-codes: 1}
		counts[<-codes]++
		if counts[http.StatusCreated] != 1 || counts[http.StatusConflict] != 1 {
			t.Fatalf("setup statuses = %v", counts)
		}
		if count, err := store.CountUsers(context.Background()); err != nil || count != 1 {
			t.Fatalf("setup left %d users: %v", count, err)
		}
	})
	t.Run("last admin", func(t *testing.T) {
		store := pgtest.Open(t)
		srv := httpapi.NewServer(store, nil, nil, nil)
		owner, ownerCookie := authSetup(t, srv)
		second := authUser(t, authCall(t, srv, http.MethodPost, "/api/users", map[string]string{
			"username": "second", "displayName": "B", "role": "admin", "password": "test-password",
		}, ownerCookie, http.StatusCreated))
		secondCookie := authCookie(t, authCall(t, srv, http.MethodPost, "/api/auth/login", map[string]string{
			"username": "second", "password": "test-password",
		}, nil, http.StatusOK))
		start := make(chan struct{})
		codes := make(chan int, 2)
		for _, entry := range []struct {
			ID     string
			Cookie *http.Cookie
		}{{owner.ID, ownerCookie}, {second.ID, secondCookie}} {
			go func() {
				<-start
				req := httptest.NewRequest(http.MethodPatch, "/api/users/"+entry.ID, strings.NewReader(`{"disabled":true}`))
				req.AddCookie(entry.Cookie)
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, req)
				codes <- rec.Code
			}()
		}
		close(start)
		counts := map[int]int{<-codes: 1}
		counts[<-codes]++
		if counts[http.StatusOK] != 1 || counts[http.StatusConflict] != 1 {
			t.Fatalf("admin update statuses = %v", counts)
		}
		users, err := store.ListUsers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		enabledAdmins := 0
		for _, user := range users {
			if user.Role == domain.UserRoleAdmin && !user.Disabled {
				enabledAdmins++
			}
		}
		if enabledAdmins != 1 {
			t.Fatalf("enabled admins = %d, want 1", enabledAdmins)
		}
	})
}
