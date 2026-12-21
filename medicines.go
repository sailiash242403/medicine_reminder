package main

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validateMedicineName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ") // trim and collapse extra spaces
	if name == "" {
		return "", errors.New("please enter a medicine name")
	}
	if utf8.RuneCountInString(name) > 100 {
		return "", errors.New("medicine name must be 100 characters or fewer")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("medicine name contains invalid characters")
		}
	}
	return name, nil
}

// /api/medicines
//   GET              -> list my medicines
//   POST {"name":""} -> add a medicine
//   DELETE ?id=123   -> remove one of my medicines
func (a *App) medicines(w http.ResponseWriter, r *http.Request, u AuthUser) {
	switch r.Method {

	case http.MethodGet:
		list, err := a.store.ListMedicines(r.Context(), u.ID)
		if err != nil {
			log.Printf("ListMedicines: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"medicines": list})

	case http.MethodPost:
		var req struct {
			Name string `json:"name"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		name, err := validateMedicineName(req.Name)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
			return
		}
		m, err := a.store.AddMedicine(r.Context(), u.ID, name)
		switch {
		case errors.Is(err, ErrMedicineExists):
			writeJSON(w, http.StatusConflict, ErrorResponse{err.Error()})
		case errors.Is(err, ErrMedicineLimit):
			writeJSON(w, http.StatusBadRequest, ErrorResponse{err.Error()})
		case err != nil:
			log.Printf("AddMedicine: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
		default:
			writeJSON(w, http.StatusCreated, m)
		}

	case http.MethodDelete:
		id, err := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{"invalid id"})
			return
		}
		deleted, err := a.store.DeleteMedicine(r.Context(), u.ID, id)
		if err != nil {
			log.Printf("DeleteMedicine: %v", err)
			writeJSON(w, http.StatusInternalServerError, ErrorResponse{"internal error"})
			return
		}
		if !deleted {
			writeJSON(w, http.StatusNotFound, ErrorResponse{"medicine not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"message": "removed"})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, ErrorResponse{"method not allowed"})
	}
}
