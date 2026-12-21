package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	ErrReminderExists   = errors.New("you already have this reminder")
	ErrReminderLimit    = errors.New("reminder limit reached")
	ErrMedicineNotFound = errors.New("medicine not found")
)

const maxReminders = 20 // per user

type Reminder struct {
	ID           int64  `json:"id"`
	MedicineID   int64  `json:"medicine_id"`
	MedicineName string `json:"medicine_name"`
	Time         string `json:"time"`     // "HH:MM" (24h) in Timezone
	Days         []int  `json:"days"`     // 0 = Sunday ... 6 = Saturday
	Timezone     string `json:"timezone"` // IANA name, e.g. "Asia/Kolkata"
	SMS          bool   `json:"sms"`
	Note         string `json:"note"`
}

// ---------- helpers ----------

func fmtMinute(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func maskToDays(mask int) []int {
	days := []int{}
	for d := 0; d < 7; d++ {
		if mask&(1<<uint(d)) != 0 {
			days = append(days, d)
		}
	}
	return days
}

func daysToMask(days []int) int {
	mask := 0
	for _, d := range days {
		mask |= 1 << uint(d)
	}
	return mask
}

// ---------- migration ----------

// migrateReminders must run after migrateAuth (it references the medicines table).
func (s *Store) migrateReminders(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS reminders (
	id            BIGSERIAL    PRIMARY KEY,
	user_id       BIGINT       NOT NULL REFERENCES users(id)     ON DELETE CASCADE,
	medicine_id   BIGINT       NOT NULL REFERENCES medicines(id) ON DELETE CASCADE,
	minute_of_day INT          NOT NULL CHECK (minute_of_day BETWEEN 0 AND 1439),
	days_mask     INT          NOT NULL CHECK (days_mask BETWEEN 1 AND 127),
	timezone      TEXT         NOT NULL,
	sms           BOOLEAN      NOT NULL DEFAULT true,
	note          VARCHAR(100) NOT NULL DEFAULT '',
	last_sent_on  DATE,
	created_at    TIMESTAMPTZ  NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS reminders_uniq
	ON reminders (user_id, medicine_id, minute_of_day, days_mask);`)
	return err
}

// ---------- user-facing queries ----------

// AddReminder checks that the medicine belongs to the user and that the user is
// under the reminder limit, all in one statement.
func (s *Store) AddReminder(ctx context.Context, userID, medicineID int64,
	minute, mask int, tz string, sms bool, note string) (int64, error) {

	var id int64
	err := s.db.QueryRowContext(ctx, `
INSERT INTO reminders (user_id, medicine_id, minute_of_day, days_mask, timezone, sms, note)
SELECT $1::bigint, m.id, $3::int, $4::int, $5::text, $6::boolean, $7::varchar
FROM medicines m
WHERE m.id = $2::bigint AND m.user_id = $1::bigint
  AND (SELECT count(*) FROM reminders WHERE user_id = $1::bigint) < $8::int
RETURNING id`,
		userID, medicineID, minute, mask, tz, sms, note, maxReminders).Scan(&id)

	if errors.Is(err, sql.ErrNoRows) {
		// either the medicine isn't theirs, or they hit the limit
		var owns bool
		if qerr := s.db.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM medicines WHERE id = $1 AND user_id = $2)`,
			medicineID, userID).Scan(&owns); qerr != nil {
			return 0, qerr
		}
		if !owns {
			return 0, ErrMedicineNotFound
		}
		return 0, ErrReminderLimit
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, ErrReminderExists
		}
		return 0, err
	}
	return id, nil
}

func (s *Store) ListReminders(ctx context.Context, userID int64) ([]Reminder, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id, r.medicine_id, m.name, r.minute_of_day, r.days_mask, r.timezone, r.sms, r.note
FROM reminders r JOIN medicines m ON m.id = r.medicine_id
WHERE r.user_id = $1
ORDER BY r.minute_of_day, r.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := []Reminder{} // never nil, so JSON is [] not null
	for rows.Next() {
		var (
			r            Reminder
			minute, mask int
		)
		if err := rows.Scan(&r.ID, &r.MedicineID, &r.MedicineName, &minute, &mask,
			&r.Timezone, &r.SMS, &r.Note); err != nil {
			return nil, err
		}
		r.Time = fmtMinute(minute)
		r.Days = maskToDays(mask)
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *Store) DeleteReminder(ctx context.Context, userID, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM reminders WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---------- scheduler queries ----------

type dueCandidate struct {
	ID           int64
	Mobile       string
	MedicineName string
	Note         string
	Timezone     string
	Minute       int
	Mask         int
	LastSentOn   sql.NullTime
}

// ListSMSReminders returns every reminder that has SMS turned on.
func (s *Store) ListSMSReminders(ctx context.Context) ([]dueCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT r.id, u.mobile, m.name, r.note, r.timezone, r.minute_of_day, r.days_mask, r.last_sent_on
FROM reminders r
JOIN users u     ON u.id = r.user_id
JOIN medicines m ON m.id = r.medicine_id
WHERE r.sms`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []dueCandidate
	for rows.Next() {
		var d dueCandidate
		if err := rows.Scan(&d.ID, &d.Mobile, &d.MedicineName, &d.Note, &d.Timezone,
			&d.Minute, &d.Mask, &d.LastSentOn); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// ClaimReminder marks a reminder as sent for the given local date ("2006-01-02").
// It returns true for exactly one caller per date, so a reminder is never sent
// twice even if two server instances run at once.
func (s *Store) ClaimReminder(ctx context.Context, id int64, localDate string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
UPDATE reminders SET last_sent_on = $2::date
WHERE id = $1 AND (last_sent_on IS NULL OR last_sent_on < $2::date)`, id, localDate)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UnclaimReminder lets the scheduler retry if the SMS provider failed.
func (s *Store) UnclaimReminder(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE reminders SET last_sent_on = NULL WHERE id = $1`, id)
	return err
}
