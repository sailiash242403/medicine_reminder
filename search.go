package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"
)

type UserInfo struct {
	ID        int64
	Mobile    string
	CreatedAt time.Time
}

// FindUserByMobile does an exact match on the unique mobile column (indexed).
func (s *Store) FindUserByMobile(ctx context.Context, mobile string) (*UserInfo, error) {
	u := &UserInfo{}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, mobile, created_at FROM users WHERE mobile = $1`, mobile).
		Scan(&u.ID, &u.Mobile, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

// maskMobile hides the middle digits: 9876543210 -> 98******10
func maskMobile(m string) string {
	if len(m) < 5 {
		return m
	}
	return m[:2] + string(repeatByte('*', len(m)-4)) + m[len(m)-2:]
}

func repeatByte(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// GET /api/users/search?mobile=9876543210   (login required)
//
// Privacy choices:
//   - exact match only: no prefix or partial search, so numbers can't be browsed
//   - returns only a masked number, the join date and an "is_you" flag
//     (never the id, password hash, medicines or reminders)
//   - has its own, stricter rate limit (see main.go)
func (a *App) searchUser(w http.ResponseWriter, r *http.Request, u AuthUser) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
		return
	}

	mobile, err := normalizeMobile(r.URL.Query().Get("mobile"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		return
	}

	found, err := a.store.FindUserByMobile(r.Context(), mobile)
	if errors.Is(err, ErrUserNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"found": false})
		return
	}
	if err != nil {
		log.Printf("FindUserByMobile: %v", err)
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"found": true,
		"user": map[string]any{
			"mobile":       maskMobile(found.Mobile),
			"member_since": found.CreatedAt,
			"is_you":       found.ID == u.ID,
		},
	})
}
