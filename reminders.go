package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	_ "time/tzdata" // bundle the time-zone database so it works on any machine
)

const (
	schedulerTick     = 30 * time.Second
	reminderGraceMins = 10 // if the server was down, still send up to 10 min late
)

func validateNote(raw string) (string, error) {
	note := strings.Join(strings.Fields(raw), " ")
	if utf8.RuneCountInString(note) > 100 {
		return "", errors.New("note must be 100 characters or fewer")
	}
	for _, r := range note {
		if unicode.IsControl(r) {
			return "", errors.New("note contains invalid characters")
		}
	}
	return note, nil
}

// /api/reminders
//   GET            -> list my reminders
//   POST {...}     -> create a reminder for one of my medicines
//   DELETE ?id=123 -> remove a reminder
func (a *App) reminders(w http.ResponseWriter, r *http.Request, u AuthUser) {
	switch r.Method {

	case http.MethodGet:
		list, err := a.store.ListReminders(r.Context(), u.ID)
		if err != nil {
			log.Printf("ListReminders: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"reminders": list})

	case http.MethodPost:
		var req struct {
			MedicineID int64  `json:"medicine_id"`
			Time       string `json:"time"` // "HH:MM"
			Days       []int  `json:"days"` // 0 = Sunday ... 6 = Saturday
			Timezone   string `json:"timezone"`
			SMS        bool   `json:"sms"`
			Note       string `json:"note"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}

		if req.MedicineID <= 0 {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"please choose a medicine"})
			return
		}
		t, err := time.Parse("15:04", req.Time)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"time must look like 08:30"})
			return
		}
		minute := t.Hour()*60 + t.Minute()

		if len(req.Days) == 0 || len(req.Days) > 7 {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"choose at least one day"})
			return
		}
		for _, d := range req.Days {
			if d < 0 || d > 6 {
				writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid day"})
				return
			}
		}
		mask := daysToMask(req.Days) // duplicates collapse automatically

		if req.Timezone == "" || req.Timezone == "Local" {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid time zone"})
			return
		}
		if _, err := time.LoadLocation(req.Timezone); err != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid time zone"})
			return
		}

		note, err := validateNote(req.Note)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
			return
		}

		id, err := a.store.AddReminder(r.Context(), u.ID, req.MedicineID, minute, mask, req.Timezone, req.SMS, note)
		switch {
		case errors.Is(err, ErrMedicineNotFound):
			writeJSON(w, http.StatusNotFound, ErrorResponse{err.Error()})
		case errors.Is(err, ErrReminderLimit):
			writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		case errors.Is(err, ErrReminderExists):
			writeJSON(w, http.StatusConflict, ErrorResponse{err.Error()})
		case err != nil:
			log.Printf("AddReminder: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		default:
			writeJSON(w, http.StatusCreated, map[string]any{"id": id, "message": "reminder set"})
		}

	case http.MethodDelete:
		id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid id"})
			return
		}
		deleted, err := a.store.DeleteReminder(r.Context(), u.ID, id)
		if err != nil {
			log.Printf("DeleteReminder: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
			return
		}
		if !deleted {
			writeJSON(w, http.StatusNotFound, ErrorResponse{"reminder not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": "removed"})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
	}
}

// ---------- background scheduler ----------

// runScheduler wakes up every 30 seconds and sends an SMS for each reminder
// whose time has arrived. It runs until ctx is cancelled.
func (a *App) runScheduler(ctx context.Context) {
	log.Println("reminder scheduler started")
	ticker := time.NewTicker(schedulerTick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.dispatchDue(ctx)
		}
	}
}

func (a *App) dispatchDue(ctx context.Context) {
	list, err := a.store.ListSMSReminders(ctx)
	if err != nil {
		log.Printf("scheduler: list reminders: %v", err)
		return
	}

	now := time.Now()
	locations := map[string]*time.Location{}

	for _, d := range list {
		loc, ok := locations[d.Timezone]
		if !ok {
			loc, err = time.LoadLocation(d.Timezone)
			if err != nil {
				log.Printf("scheduler: bad time zone %q on reminder %d", d.Timezone, d.ID)
				continue
			}
			locations[d.Timezone] = loc
		}

		local := now.In(loc)

		// today must be one of the chosen days
		if d.Mask&(1<<uint(local.Weekday())) == 0 {
			continue
		}
		// it must be the reminder time (or within the grace window after it)
		cur := local.Hour()*60 + local.Minute()
		if cur < d.Minute || cur >= d.Minute+reminderGraceMins {
			continue
		}
		// already sent today?
		date := local.Format("2006-01-02")
		if d.LastSentOn.Valid && d.LastSentOn.Time.Format("2006-01-02") >= date {
			continue
		}

		claimed, err := a.store.ClaimReminder(ctx, d.ID, date)
		if err != nil {
			log.Printf("scheduler: claim %d: %v", d.ID, err)
			continue
		}
		if !claimed {
			continue
		}

		msg := "Medicine reminder: time to take " + d.MedicineName + "."
		if d.Note != "" {
			msg += " " + d.Note
		}
		if err := a.sms.Send(ctx, d.Mobile, msg); err != nil {
			log.Printf("scheduler: sms for reminder %d failed: %v", d.ID, err)
			_ = a.store.UnclaimReminder(ctx, d.ID) // retry on the next tick
		}
	}
}
