package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

var (
	ErrMobileExists     = errors.New("mobile number already registered")
	ErrOTPTooSoon       = errors.New("an OTP was sent recently, please wait before requesting another")
	ErrOTPInvalid       = errors.New("invalid or expired OTP")
	ErrTooManyAttempts  = errors.New("too many wrong attempts, please request a new OTP")
	maxOTPAttempts      = 5
)

type Store struct {
	db *sql.DB
}

func NewStore(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		return nil, err
	}
	s := &Store{db: db}
	return s, s.migrate(ctx)
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS users (
	id            BIGSERIAL PRIMARY KEY,
	mobile        VARCHAR(10) NOT NULL UNIQUE,   -- unique index on mobile
	password_hash TEXT        NOT NULL,
	created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS otps (
	mobile     VARCHAR(10) PRIMARY KEY,
	code_hash  TEXT        NOT NULL,
	expires_at TIMESTAMPTZ NOT NULL,
	attempts   INT         NOT NULL DEFAULT 0,
	sent_at    TIMESTAMPTZ NOT NULL
);`)
	return err
}

// ---------- Users ----------

func (s *Store) UserExists(ctx context.Context, mobile string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE mobile = $1)`, mobile).Scan(&exists)
	return exists, err
}

func (s *Store) CreateUser(ctx context.Context, mobile string, hash []byte) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO users (mobile, password_hash) VALUES ($1, $2) RETURNING id`,
		mobile, string(hash)).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation
			return 0, ErrMobileExists
		}
		return 0, err
	}
	return id, nil
}

// ---------- OTPs ----------

// SaveOTP stores the hashed OTP. It refuses (ErrOTPTooSoon) if one was sent
// less than cooldownSecs ago for the same number.
func (s *Store) SaveOTP(ctx context.Context, mobile, codeHash string, ttlSecs, cooldownSecs int) error {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO otps (mobile, code_hash, expires_at, attempts, sent_at)
VALUES ($1, $2, now() + make_interval(secs => $3::double precision), 0, now())
ON CONFLICT (mobile) DO UPDATE
	SET code_hash  = EXCLUDED.code_hash,
	    expires_at = EXCLUDED.expires_at,
	    attempts   = 0,
	    sent_at    = now()
	WHERE otps.sent_at < now() - make_interval(secs => $4::double precision)`,
		mobile, codeHash, ttlSecs, cooldownSecs)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrOTPTooSoon
	}
	return nil
}

// VerifyOTP checks the OTP. A correct OTP is consumed (single use).
// Wrong guesses are counted and the OTP is burned after maxOTPAttempts.
func (s *Store) VerifyOTP(ctx context.Context, mobile, givenHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var (
		storedHash string
		expired    bool
		attempts   int
	)
	err = tx.QueryRowContext(ctx,
		`SELECT code_hash, expires_at < now(), attempts FROM otps WHERE mobile = $1 FOR UPDATE`,
		mobile).Scan(&storedHash, &expired, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOTPInvalid
	}
	if err != nil {
		return err
	}

	deleteOTP := func() error {
		_, err := tx.ExecContext(ctx, `DELETE FROM otps WHERE mobile = $1`, mobile)
		return err
	}

	switch {
	case expired:
		if err := deleteOTP(); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrOTPInvalid

	case attempts >= maxOTPAttempts:
		if err := deleteOTP(); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrTooManyAttempts

	case subtle.ConstantTimeCompare([]byte(storedHash), []byte(givenHash)) != 1:
		if _, err := tx.ExecContext(ctx,
			`UPDATE otps SET attempts = attempts + 1 WHERE mobile = $1`, mobile); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return ErrOTPInvalid
	}

	// correct code: consume it
	if err := deleteOTP(); err != nil {
		return err
	}
	return tx.Commit()
}
