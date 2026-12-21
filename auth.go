package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookie = "session"
	sessionTTL    = 7 * 24 * time.Hour
)

type AuthUser struct {
	ID     int64
	Mobile string
}

// dummyHash is compared against when the mobile number is unknown, so a login
// for a non-existent user takes about as long as one for a real user.
var dummyHash = func() []byte {
	h, _ := bcrypt.GenerateFromPassword([]byte("dummy-password-for-timing"), bcrypt.DefaultCost)
	return h
}()

// newToken returns a random session token (sent to the browser) and its
// SHA-256 hash (stored in the database).
func newToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, hashToken(token), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *App) setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,                 // JavaScript cannot read it
		Secure:   a.secureCookies,      // HTTPS only when TLS is enabled
		SameSite: http.SameSiteStrictMode,
	})
}

// POST /api/login  {"mobile":"...","password":"..."}
func (a *App) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
		return
	}
	var req struct {
		Mobile   string `json:"mobile"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}

	const badCreds = "invalid mobile number or password"

	mobile, err := normalizeMobile(req.Mobile)
	if err != nil || len(req.Password) == 0 || len(req.Password) > 72 {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{badCreds})
		return
	}

	userID, hash, err := a.store.GetUserByMobile(r.Context(), mobile)
	if errors.Is(err, ErrUserNotFound) {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(req.Password)) // timing equalizer
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{badCreds})
		return
	}
	if err != nil {
		log.Printf("GetUserByMobile: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		writeJSON(w, http.StatusUnauthorized, ErrorResponse{badCreds})
		return
	}

	token, tokenHash, err := newToken()
	if err != nil {
		log.Printf("newToken: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}
	if err := a.store.CreateSession(r.Context(), userID, tokenHash, sessionTTL); err != nil {
		log.Printf("CreateSession: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	a.setSessionCookie(w, token, int(sessionTTL.Seconds()))
	writeJSON(w, http.StatusOK, map[string]any{"mobile": mobile, "message": "logged in"})
}

// requireAuth wraps a handler so it only runs for a logged-in user.
// For anything other than GET it also requires the X-Requested-With header,
// which a cross-site form or image tag cannot send (CSRF protection on top
// of SameSite=Strict cookies).
func (a *App) requireAuth(next func(http.ResponseWriter, *http.Request, AuthUser)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			r.Header.Get("X-Requested-With") != "fetch" {
			writeJSON(w, http.StatusForbidden, ErrorResponse{"missing X-Requested-With header"})
			return
		}

		c, err := r.Cookie(sessionCookie)
		if err != nil || c.Value == "" {
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{"not logged in"})
			return
		}

		id, mobile, err := a.store.UserBySession(r.Context(), hashToken(c.Value))
		if errors.Is(err, sql.ErrNoRows) {
			a.setSessionCookie(w, "", -1) // clear the stale cookie
			writeJSON(w, http.StatusUnauthorized, ErrorResponse{"session expired, please log in again"})
			return
		}
		if err != nil {
			log.Printf("UserBySession: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
			return
		}

		next(w, r, AuthUser{ID: id, Mobile: mobile})
	}
}

// GET /api/me
func (a *App) me(w http.ResponseWriter, r *http.Request, u AuthUser) {
	writeJSON(w, http.StatusOK, map[string]any{"mobile": u.Mobile})
}

// POST /api/logout
func (a *App) logout(w http.ResponseWriter, r *http.Request, u AuthUser) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := a.store.DeleteSession(r.Context(), hashToken(c.Value)); err != nil {
			log.Printf("DeleteSession: %v", err)
		}
	}
	a.setSessionCookie(w, "", -1)
	writeJSON(w, http.StatusOK, map[string]any{"message": "logged out"})
}
