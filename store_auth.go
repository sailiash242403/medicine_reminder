package main

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrUserNotFound   = errors.New("user not found")
	ErrMedicineExists = errors.New("this medicine is already in your list")
	ErrMedicineLimit  = errors.New("medicine limit reached")
)

const maxMedicines = 100 // per user

type Medicine struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) migrateAuth(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT        PRIMARY KEY,
	user_id    BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TIMESTAMPTZ NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS sessions_user_idx ON sessions (user_id);

CREATE TABLE IF NOT EXISTS medicines (
	id         BIGSERIAL    PRIMARY KEY,
	user_id    BIGINT       NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name       VARCHAR(100) NOT NULL,
	created_at TIMESTAMPTZ  NOT NULL DEFAULT now()
);
-- same medicine name (ignoring case) cannot be added twice by one user
CREATE UNIQUE INDEX IF NOT EXISTS medicines_user_name_uniq ON medicines (user_id, lower(name));`)
	return err
}

// ---------- Login / sessions ----------

func (s *Store) GetUserByMobile(ctx context.Context, mobile string) (id int64, passwordHash string, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT id, password_hash FROM users WHERE mobile = $1`, mobile).Scan(&id, &passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrUserNotFound
	}
	return id, passwordHash, err
}

func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash string, ttl time.Duration) error {
	// tidy up this user's expired sessions while we're here
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE user_id = $1 AND expires_at < now()`, userID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at)
		 VALUES ($1, $2, now() + make_interval(secs => $3::double precision))`,
		tokenHash, userID, ttl.Seconds())
	return err
}

func (s *Store) UserBySession(ctx context.Context, tokenHash string) (userID int64, mobile string, err error) {
	err = s.db.QueryRowContext(ctx, `
SELECT u.id, u.mobile
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = $1 AND s.expires_at > now()`, tokenHash).Scan(&userID, &mobile)
	return
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

// ---------- Medicines ----------

func (s *Store) AddMedicine(ctx context.Context, userID int64, name string) (*Medicine, error) {
	m := &Medicine{Name: name}
	err := s.db.QueryRowContext(ctx, `
INSERT INTO medicines (user_id, name)
SELECT $1::bigint, $2::varchar
WHERE (SELECT count(*) FROM medicines WHERE user_id = $1::bigint) < $3::int
RETURNING id, created_at`, userID, name, maxMedicines).Scan(&m.ID, &m.CreatedAt)

	if errors.Is(err, sql.ErrNoRows) { // WHERE clause blocked the insert
		return nil, ErrMedicineLimit
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrMedicineExists
		}
		return nil, err
	}
	return m, nil
}

func (s *Store) ListMedicines(ctx context.Context, userID int64) ([]Medicine, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, created_at FROM medicines WHERE user_id = $1 ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := []Medicine{} // never nil, so JSON is [] not null
	for rows.Next() {
		var m Medicine
		if err := rows.Scan(&m.ID, &m.Name, &m.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, m)
	}
	return list, rows.Err()
}

// DeleteMedicine removes a medicine only if it belongs to the user.
func (s *Store) DeleteMedicine(ctx context.Context, userID, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM medicines WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
