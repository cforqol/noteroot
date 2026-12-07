package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/login"
)

// sessionCookieName is the login-mode session cookie (ADR 0005).
const sessionCookieName = "nr_session"

// maxLoginBody bounds the login request; a username and password never
// need more.
const maxLoginBody = 4 << 10

// authMiddleware is the authentication layer for the configured mode:
// forward-auth header, nothing, or a login session.
func (s *Server) authMiddleware() func(http.Handler) http.Handler {
	if s.cfg.AuthMode == config.AuthLogin {
		return s.sessionAuth
	}
	return Auth(s.cfg.AuthMode)
}

func sessionToken(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// sessionAuth admits a request carrying a live session cookie. In login
// mode X-Auth-User is never consulted: a stray or forged header cannot
// sign anyone in.
func (s *Server) sessionAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.sessions.Valid(sessionToken(r)) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
			return
		}
		user := s.cfg.LoginUser
		setPrincipal(r.Context(), user)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyUser, user)))
	})
}

// secureCookie reports whether the session cookie must carry Secure: the
// request arrived over TLS, the public origin is https, or a trusted
// proxy says it terminated TLS.
func (s *Server) secureCookie(r *http.Request) bool {
	if r.TLS != nil || strings.HasPrefix(s.cfg.PublicOrigin, "https://") {
		return true
	}
	return peerTrusted(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) loginEnabled(w http.ResponseWriter) bool {
	if s.cfg.AuthMode != config.AuthLogin {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "login mode is not enabled"})
		return false
	}
	return true
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// authLogin checks the credential and starts a session. The password is
// verified (or burned against a dummy hash for an unknown user) on every
// attempt so timing does not reveal which part was wrong; the typed
// user name is never logged, since people paste passwords into it.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	var req loginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	ok := false
	if login.UserEqual(req.Username, s.cfg.LoginUser) {
		ok = login.Verify(req.Password, s.cfg.LoginPasswordHash)
	} else {
		login.Burn(req.Password)
	}
	if !ok {
		s.log.WarnContext(r.Context(), "auth login failed", "ip", clientIP(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	tok, err := s.sessions.Create()
	if err != nil {
		s.log.ErrorContext(r.Context(), "auth session create failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	max := s.sessions.MaxAge()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tok,
		Path:     "/",
		Expires:  time.Now().Add(max),
		MaxAge:   int(max.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.secureCookie(r),
	})
	s.log.InfoContext(r.Context(), "auth login ok", "ip", clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

// authLogout ends the caller's own session and clears the cookie.
func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	s.sessions.Revoke(sessionToken(r))
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   s.secureCookie(r),
	})
	s.log.InfoContext(r.Context(), "auth logout", "ip", clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

// authSession tells the UI which mode is active and whether this
// request is signed in, so it knows whether to show the login form. It
// is open to everyone and reveals nothing beyond the user's own state.
func (s *Server) authSession(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{"mode": string(s.cfg.AuthMode), "authenticated": false, "user": nil}
	switch s.cfg.AuthMode {
	case config.AuthLogin:
		if s.sessions.Valid(sessionToken(r)) {
			resp["authenticated"] = true
			resp["user"] = s.cfg.LoginUser
		}
	case config.AuthNone:
		resp["authenticated"] = true
	default:
		if u := r.Header.Get("X-Auth-User"); u != "" && peerTrusted(r) {
			resp["authenticated"] = true
			resp["user"] = u
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
