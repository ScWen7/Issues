package httpapi

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ScWen7/AgentPlatform/internal/domain"
	"github.com/ScWen7/AgentPlatform/internal/repo"
	"github.com/ScWen7/AgentPlatform/internal/workflow"
)

const sessionCookieName = "ap_session"
const sessionMaxAge = 14 * 24 * 3600

type currentUserKey struct{}

func currentUserFromContext(ctx context.Context) *domain.User {
	u, _ := ctx.Value(currentUserKey{}).(*domain.User)
	return u
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, 210000, 32)
	if err != nil {
		return "", err
	}
	return "pbkdf2_sha256$210000$" + base64.StdEncoding.EncodeToString(salt) + "$" + base64.StdEncoding.EncodeToString(key), nil
}

func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" || parts[1] != "210000" {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) != 16 {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil || len(want) != 32 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, 210000, 32)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func sessionTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newUserSession(userID string) (domain.UserSession, string, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return domain.UserSession{}, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	now := time.Now().UTC()
	return domain.UserSession{
		TokenHash: sessionTokenHash(token), UserID: userID,
		ExpiresAt: now.Add(sessionMaxAge * time.Second), CreatedAt: now, LastSeenAt: now,
	}, token, nil
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
}

func (s *Server) requestUser(r *http.Request) (*domain.User, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if errors.Is(err, http.ErrNoCookie) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess, err := s.store.GetUserSession(r.Context(), sessionTokenHash(cookie.Value))
	if errors.Is(err, repo.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !sess.ExpiresAt.After(time.Now()) {
		return nil, nil
	}
	u, err := s.store.GetUser(r.Context(), sess.UserID)
	if errors.Is(err, repo.ErrNotFound) || (err == nil && u.Disabled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if time.Since(sess.LastSeenAt) > 5*time.Minute {
		_ = s.store.TouchUserSession(r.Context(), sess.TokenHash, time.Now().UTC())
	}
	return &u, nil
}

func (s *Server) serveAuthenticated(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		s.mux.ServeHTTP(w, r)
		return
	}
	switch r.URL.Path {
	case "/api/health", "/api/auth/status", "/api/auth/setup", "/api/auth/login", "/api/auth/logout", "/api/copilot/tool", "/api/context-mcp/tool":
		s.mux.ServeHTTP(w, r)
		return
	}
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var u *domain.User
	if count > 0 {
		u, err = s.requestUser(r)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
	}
	if count > 0 && u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	if u != nil {
		ctx := context.WithValue(r.Context(), currentUserKey{}, u)
		ctx = workflow.WithPreferredMemberID(ctx, u.ID)
		r = r.WithContext(ctx)
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) hasUsers(ctx context.Context) (bool, error) {
	count, err := s.store.CountUsers(ctx)
	return count > 0, err
}

func auditActorLabel(r *http.Request, fallback string) string {
	if u := currentUserFromContext(r.Context()); u != nil {
		return u.Label()
	}
	if v := strings.TrimSpace(fallback); v != "" {
		return v
	}
	return "human"
}

func (s *Server) registerAuthRoutes() {
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/setup", s.handleAuthSetup)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("GET /api/auth/me", s.handleAuthMe)
	s.mux.HandleFunc("POST /api/auth/password", s.handleAuthPassword)
	s.mux.HandleFunc("GET /api/users", s.handleListUsers)
	s.mux.HandleFunc("POST /api/users", s.handleCreateUser)
	s.mux.HandleFunc("PATCH /api/users/{id}", s.handleUpdateUser)
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var u *domain.User
	if count > 0 {
		u, err = s.requestUser(r)
		if err != nil {
			writeAuthError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"setupRequired": count == 0, "authenticated": u != nil, "user": u})
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{2,}$`)

type createUserInput struct {
	Username    string          `json:"username"`
	DisplayName string          `json:"displayName"`
	Email       string          `json:"email"`
	Role        domain.UserRole `json:"role"`
	Title       string          `json:"title"`
	Password    string          `json:"password"`
}

func (in createUserInput) user() (domain.User, error) {
	username := strings.ToLower(strings.TrimSpace(in.Username))
	if !usernamePattern.MatchString(username) {
		return domain.User{}, fmt.Errorf("用户名至少 2 位，仅支持字母、数字、下划线、点和短横线")
	}
	if strings.TrimSpace(in.DisplayName) == "" {
		return domain.User{}, fmt.Errorf("请填写姓名")
	}
	if utf8.RuneCountInString(in.Password) < 6 {
		return domain.User{}, fmt.Errorf("密码至少 6 位")
	}
	role := in.Role
	if role == "" {
		role = domain.UserRoleMember
	}
	if role != domain.UserRoleAdmin && role != domain.UserRoleMember {
		return domain.User{}, fmt.Errorf("角色须为 admin 或 member")
	}
	passwordHash, err := hashPassword(in.Password)
	if err != nil {
		return domain.User{}, err
	}
	now := time.Now().UTC()
	return domain.User{
		ID: uuid.NewString(), Username: username, DisplayName: strings.TrimSpace(in.DisplayName),
		Email: strings.TrimSpace(in.Email), Role: role, Title: strings.TrimSpace(in.Title),
		PasswordHash: passwordHash, CreatedAt: now, UpdatedAt: now,
	}, nil
}

var errSetupComplete = errors.New("系统已完成初始化")
var errAdminRequired = errors.New("需要管理员权限")
var errLastAdmin = errors.New("请保留至少一位启用中的管理员")
var errInvalidCredentials = errors.New("用户名或密码错误")

func writeAuthError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, errSetupComplete), errors.Is(err, errLastAdmin):
		status = http.StatusConflict
	case errors.Is(err, errAdminRequired):
		status = http.StatusForbidden
	case errors.Is(err, errInvalidCredentials):
		status = http.StatusUnauthorized
	case errors.Is(err, repo.ErrNotFound):
		status = http.StatusNotFound
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		status = http.StatusConflict
		err = fmt.Errorf("用户名已存在")
	}
	writeErr(w, status, err)
}

func (s *Server) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		writeAuthError(w, err)
		return
	}
	if count > 0 {
		writeAuthError(w, errSetupComplete)
		return
	}
	var in createUserInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	in.Role = domain.UserRoleAdmin
	u, err := in.user()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sess, token, err := newUserSession(u.ID)
	if err != nil {
		writeAuthError(w, err)
		return
	}
	err = s.store.WithTransaction(r.Context(), func(tx repo.Store) error {
		if err := tx.LockUsers(r.Context()); err != nil {
			return err
		}
		count, err := tx.CountUsers(r.Context())
		if err != nil {
			return err
		}
		if count > 0 {
			return errSetupComplete
		}
		if err := tx.CreateUser(r.Context(), u); err != nil {
			return err
		}
		return tx.CreateUserSession(r.Context(), sess)
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	setSessionCookie(w, r, token, sessionMaxAge)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var u domain.User
	var token string
	err := s.store.WithTransaction(r.Context(), func(tx repo.Store) error {
		var err error
		u, err = tx.GetUserByUsername(r.Context(), in.Username)
		if errors.Is(err, repo.ErrNotFound) || (err == nil && (u.Disabled || !verifyPassword(u.PasswordHash, in.Password))) {
			return errInvalidCredentials
		}
		if err != nil {
			return err
		}
		var sess domain.UserSession
		sess, token, err = newUserSession(u.ID)
		if err != nil {
			return err
		}
		return tx.CreateUserSession(r.Context(), sess)
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	setSessionCookie(w, r, token, sessionMaxAge)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if err := s.store.DeleteUserSession(r.Context(), sessionTokenHash(cookie.Value)); err != nil {
			writeAuthError(w, err)
			return
		}
	}
	setSessionCookie(w, r, "", -1)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	u := currentUserFromContext(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	u := currentUserFromContext(r.Context())
	if u == nil {
		writeErr(w, http.StatusUnauthorized, fmt.Errorf("请先登录"))
		return
	}
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if utf8.RuneCountInString(in.NewPassword) < 6 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("新密码至少 6 位"))
		return
	}
	err := s.store.WithTransaction(r.Context(), func(tx repo.Store) error {
		if err := tx.LockUsers(r.Context()); err != nil {
			return err
		}
		fresh, err := tx.GetUser(r.Context(), u.ID)
		if err != nil {
			return err
		}
		if fresh.Disabled || !verifyPassword(fresh.PasswordHash, in.CurrentPassword) {
			return errInvalidCredentials
		}
		fresh.PasswordHash, err = hashPassword(in.NewPassword)
		if err != nil {
			return err
		}
		fresh.UpdatedAt = time.Now().UTC()
		return tx.UpdateUser(r.Context(), fresh)
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": nonNil(users)})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	actor := currentUserFromContext(r.Context())
	if actor != nil && actor.Role != domain.UserRoleAdmin {
		writeAuthError(w, errAdminRequired)
		return
	}
	var in createUserInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	u, err := in.user()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	err = s.store.WithTransaction(r.Context(), func(tx repo.Store) error {
		if err := tx.LockUsers(r.Context()); err != nil {
			return err
		}
		if actor == nil {
			count, err := tx.CountUsers(r.Context())
			if err != nil {
				return err
			}
			if count > 0 {
				return errAdminRequired
			}
		} else if err := requireAdmin(r.Context(), tx, actor.ID); err != nil {
			return err
		}
		return tx.CreateUser(r.Context(), u)
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func requireAdmin(ctx context.Context, store repo.Store, id string) error {
	u, err := store.GetUser(ctx, id)
	if err != nil {
		return err
	}
	if u.Disabled || u.Role != domain.UserRoleAdmin {
		return errAdminRequired
	}
	return nil
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	actor := currentUserFromContext(r.Context())
	if actor == nil || actor.Role != domain.UserRoleAdmin {
		writeAuthError(w, errAdminRequired)
		return
	}
	var in struct {
		DisplayName *string          `json:"displayName"`
		Email       *string          `json:"email"`
		Role        *domain.UserRole `json:"role"`
		Title       *string          `json:"title"`
		Disabled    *bool            `json:"disabled"`
		Password    *string          `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.DisplayName != nil && strings.TrimSpace(*in.DisplayName) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("请填写姓名"))
		return
	}
	if in.Role != nil && *in.Role != domain.UserRoleAdmin && *in.Role != domain.UserRoleMember {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("角色须为 admin 或 member"))
		return
	}
	if in.Password != nil && utf8.RuneCountInString(*in.Password) < 6 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("密码至少 6 位"))
		return
	}
	var u domain.User
	err := s.store.WithTransaction(r.Context(), func(tx repo.Store) error {
		if err := tx.LockUsers(r.Context()); err != nil {
			return err
		}
		if err := requireAdmin(r.Context(), tx, actor.ID); err != nil {
			return err
		}
		var err error
		u, err = tx.GetUser(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		wasEnabledAdmin := u.Role == domain.UserRoleAdmin && !u.Disabled
		if in.DisplayName != nil {
			u.DisplayName = strings.TrimSpace(*in.DisplayName)
		}
		if in.Email != nil {
			u.Email = strings.TrimSpace(*in.Email)
		}
		if in.Role != nil {
			u.Role = *in.Role
		}
		if in.Title != nil {
			u.Title = strings.TrimSpace(*in.Title)
		}
		if in.Disabled != nil {
			u.Disabled = *in.Disabled
		}
		if wasEnabledAdmin && (u.Disabled || u.Role != domain.UserRoleAdmin) {
			users, err := tx.ListUsers(r.Context())
			if err != nil {
				return err
			}
			anotherAdmin := false
			for _, candidate := range users {
				if candidate.ID != u.ID && candidate.Role == domain.UserRoleAdmin && !candidate.Disabled {
					anotherAdmin = true
					break
				}
			}
			if !anotherAdmin {
				return errLastAdmin
			}
		}
		if in.Password != nil {
			u.PasswordHash, err = hashPassword(*in.Password)
			if err != nil {
				return err
			}
		}
		u.UpdatedAt = time.Now().UTC()
		if err := tx.UpdateUser(r.Context(), u); err != nil {
			return err
		}
		if u.Disabled {
			return tx.DeleteUserSessionsByUser(r.Context(), u.ID)
		}
		return nil
	})
	if err != nil {
		writeAuthError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}
