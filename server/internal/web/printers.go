package web

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"bbr/internal/printers"
	"bbr/internal/validate"
)

type PrintersHandler struct {
	service *printers.Service
	logger  *slog.Logger
}

func NewPrintersHandler(service *printers.Service, logger *slog.Logger) *PrintersHandler {
	return &PrintersHandler{service: service, logger: logger}
}

// -- Routes ----

// RegisterAdminRoutes registers routes mounted under /admin (behind RequireAdminToken).
func (h *PrintersHandler) RegisterAdminRoutes(r chi.Router) {
	r.Get("/printers", h.list)
	r.Post("/printers", h.create)
	r.Get("/printers/{id}", h.get)
	r.Patch("/printers/{id}", h.update)
	r.Get("/printers/{id}/stats", h.getStats)
	r.Put("/printers/{id}/quiet_hours", h.setQuietHours(func(p *printers.Printer) any {
		return toPrinterAdminResponse(p)
	}))
	r.Delete("/printers/{id}/quiet_hours", h.clearQuietHours(func(p *printers.Printer) any {
		return toPrinterAdminResponse(p)
	}))
	r.Post("/printers/{id}/rotate_token", h.rotateToken)
}

// RegisterPrinterRoutes registers routes mounted under /printer (behind RequirePrinterToken).
func (h *PrintersHandler) RegisterPrinterRoutes(r chi.Router) {
	r.Post("/heartbeat", h.heartbeat)
}

// RegisterUserRoutes registers routes mounted under /user (behind RequireUserToken).
func (h *PrintersHandler) RegisterUserRoutes(r chi.Router) {
	r.Get("/printers", h.listForUser)
}

// RegisterPrinterOwnerRoutes registers routes mounted under /user/printers/{id} (behind RequirePrinterOwner).
func (h *PrintersHandler) RegisterPrinterOwnerRoutes(r chi.Router) {
	r.Put("/quiet_hours", h.setQuietHours(func(p *printers.Printer) any {
		return toPrinterPublicResponse(p)
	}))
	r.Delete("/quiet_hours", h.clearQuietHours(func(p *printers.Printer) any {
		return toPrinterPublicResponse(p)
	}))
}

// -- Requests ----

type printerCreateRequest struct {
	Model         string              `json:"model"`
	PaperWidth    int                 `json:"paper_width"`
	Template      string              `json:"template"`
	Dithering     bool                `json:"dithering"`
	RecipientName string              `json:"recipient_name"`
	QuietStart    *printers.TimeOfDay `json:"quiet_start"`
	QuietEnd      *printers.TimeOfDay `json:"quiet_end"`
	Timezone      *string             `json:"timezone"`
}

type printerUpdateRequest struct {
	Model         *string `json:"model"`
	PaperWidth    *int    `json:"paper_width"`
	Template      *string `json:"template"`
	Dithering     *bool   `json:"dithering"`
	RecipientName *string `json:"recipient_name"`
}

type printerSetQuietHoursRequest struct {
	QuietStart *printers.TimeOfDay `json:"quiet_start"`
	QuietEnd   *printers.TimeOfDay `json:"quiet_end"`
	Timezone   *string             `json:"timezone"`
}

type printerHeartbeatRequest struct {
	Error *string `json:"error"`
}

// -- Responses ----

type printerPublicResponse struct {
	ID            uuid.UUID           `json:"id"`
	Model         string              `json:"model"`
	PaperWidth    int                 `json:"paper_width"`
	Template      string              `json:"template"`
	Dithering     bool                `json:"dithering"`
	RecipientName string              `json:"recipient_name"`
	QuietStart    *printers.TimeOfDay `json:"quiet_start"`
	QuietEnd      *printers.TimeOfDay `json:"quiet_end"`
	Timezone      *string             `json:"timezone"`
	Online        bool                `json:"online"`
	CreatedAt     time.Time           `json:"created_at"`
	LastUpdatedAt time.Time           `json:"last_updated_at"`
}

type printerAdminResponse struct {
	ID              uuid.UUID           `json:"id"`
	Model           string              `json:"model"`
	PaperWidth      int                 `json:"paper_width"`
	Template        string              `json:"template"`
	Dithering       bool                `json:"dithering"`
	RecipientName   string              `json:"recipient_name"`
	QuietStart      *printers.TimeOfDay `json:"quiet_start"`
	QuietEnd        *printers.TimeOfDay `json:"quiet_end"`
	Timezone        *string             `json:"timezone"`
	Error           *string             `json:"error"`
	Online          bool                `json:"online"`
	CreatedAt       time.Time           `json:"created_at"`
	LastUpdatedAt   time.Time           `json:"last_updated_at"`
	LastHeartbeatAt *time.Time          `json:"last_heartbeat_at"`
}

type printerCreateResponse struct {
	printerAdminResponse
	Token string `json:"token"`
}

type printerStatsResponse struct {
	ID              uuid.UUID  `json:"id"`
	MessagesClaimed int64      `json:"messages_claimed"`
	MessagesPrinted int64      `json:"messages_printed"`
	MessagesFailed  int64      `json:"messages_failed"`
	PrintAttempts   int64      `json:"print_attempts"`
	LastClaimedAt   *time.Time `json:"last_claimed_at"`
	LastPrintedAt   *time.Time `json:"last_printed_at"`
}

// -- Handlers ----

// -- Mix Group Handlers ----

func (h *PrintersHandler) setQuietHours(toResponse func(*printers.Printer) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
		if !ok {
			return
		}

		var req printerSetQuietHoursRequest
		if err := decodeJSONBody(w, r, &req); err != nil {
			writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
			return
		}

		params := printers.QuietHoursParams{
			QuietStart: req.QuietStart,
			QuietEnd:   req.QuietEnd,
			Timezone:   req.Timezone,
		}

		p, err := h.service.SetQuietHours(r.Context(), id, params)
		if err != nil {
			h.handleError(w, err)
			return
		}

		writeJSONResponse(w, http.StatusOK, toResponse(p))
	}
}

func (h *PrintersHandler) clearQuietHours(toResponse func(*printers.Printer) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
		if !ok {
			return
		}

		p, err := h.service.ClearQuietHours(r.Context(), id)
		if err != nil {
			h.handleError(w, err)
			return
		}

		writeJSONResponse(w, http.StatusOK, toResponse(p))
	}
}

// -- Admin Handlers ----

func (h *PrintersHandler) list(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}

	ps, err := h.service.List(r.Context(), limit, offset)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, mapSlice(ps, toPrinterAdminResponse))
}

func (h *PrintersHandler) create(w http.ResponseWriter, r *http.Request) {
	var req printerCreateRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	createParams := printers.CreateParams{
		Model:         req.Model,
		PaperWidth:    req.PaperWidth,
		Template:      req.Template,
		Dithering:     req.Dithering,
		RecipientName: req.RecipientName,
		QuietStart:    req.QuietStart,
		QuietEnd:      req.QuietEnd,
		Timezone:      req.Timezone,
	}

	p, token, err := h.service.Create(r.Context(), createParams)
	if err != nil {
		h.handleError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store") // Prevent caching of the printer token in browser
	writeJSONResponse(w, http.StatusCreated, printerCreateResponse{
		printerAdminResponse: toPrinterAdminResponse(p),
		Token:                token,
	})
}

func (h *PrintersHandler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
	if !ok {
		return
	}

	p, err := h.service.Get(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toPrinterAdminResponse(p))
}

func (h *PrintersHandler) update(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
	if !ok {
		return
	}

	var req printerUpdateRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	updateParams := printers.UpdateParams{
		Model:         req.Model,
		PaperWidth:    req.PaperWidth,
		Template:      req.Template,
		Dithering:     req.Dithering,
		RecipientName: req.RecipientName,
	}

	p, err := h.service.Update(r.Context(), id, updateParams)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toPrinterAdminResponse(p))
}

func (h *PrintersHandler) getStats(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
	if !ok {
		return
	}

	ps, err := h.service.GetStats(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toPrinterStatsResponse(ps))
}

func (h *PrintersHandler) rotateToken(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid printer ID")
	if !ok {
		return
	}

	token, err := h.service.RotateToken(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	w.Header().Set("Cache-Control", "no-store") // Prevent caching of the printer token in browser
	writeJSONResponse(w, http.StatusOK, map[string]string{"token": token})
}

// -- Printer Handlers ----

func (h *PrintersHandler) heartbeat(w http.ResponseWriter, r *http.Request) {
	id, ok := requirePrinterID(w, r, h.logger)
	if !ok {
		return
	}

	var req printerHeartbeatRequest
	if err := decodeJSONBody(w, r, &req); err != nil && !errors.Is(err, io.EOF) {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	err := h.service.Heartbeat(r.Context(), id, req.Error)
	if err != nil {
		h.handleError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// -- User Handlers ----

func (h *PrintersHandler) listForUser(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}

	printers, err := h.service.ListForUser(r.Context(), userID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, mapSlice(printers, toPrinterPublicResponse))
}

// -- Mappers ----

func toPrinterPublicResponse(p *printers.Printer) printerPublicResponse {
	return printerPublicResponse{
		ID:            p.ID,
		Model:         p.Model,
		PaperWidth:    p.PaperWidth,
		Template:      p.Template,
		Dithering:     p.Dithering,
		RecipientName: p.RecipientName,
		QuietStart:    p.QuietStart,
		QuietEnd:      p.QuietEnd,
		Timezone:      p.Timezone,
		Online:        p.IsOnline(time.Now()),
		CreatedAt:     p.CreatedAt,
		LastUpdatedAt: p.LastUpdatedAt,
	}
}

func toPrinterAdminResponse(p *printers.Printer) printerAdminResponse {
	return printerAdminResponse{
		ID:              p.ID,
		Model:           p.Model,
		PaperWidth:      p.PaperWidth,
		Template:        p.Template,
		Dithering:       p.Dithering,
		RecipientName:   p.RecipientName,
		QuietStart:      p.QuietStart,
		QuietEnd:        p.QuietEnd,
		Timezone:        p.Timezone,
		Error:           p.Error,
		Online:          p.IsOnline(time.Now()),
		CreatedAt:       p.CreatedAt,
		LastUpdatedAt:   p.LastUpdatedAt,
		LastHeartbeatAt: p.LastHeartbeatAt,
	}
}

func toPrinterStatsResponse(s *printers.PrinterStats) printerStatsResponse {
	return printerStatsResponse{
		ID:              s.ID,
		MessagesClaimed: s.MessagesClaimed,
		MessagesPrinted: s.MessagesPrinted,
		MessagesFailed:  s.MessagesFailed,
		PrintAttempts:   s.PrintAttempts,
		LastClaimedAt:   s.LastClaimedAt,
		LastPrintedAt:   s.LastPrintedAt,
	}
}

// -- Error ----

func (h *PrintersHandler) handleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, printers.ErrEmptyModel), errors.Is(err, printers.ErrModelTooLong):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrInvalidPaperWidth):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrEmptyTemplate), errors.Is(err, printers.ErrInvalidTemplate):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrEmptyRecipientName), errors.Is(err, printers.ErrRecipientNameTooLong):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrInvalidQuietHours), errors.Is(err, printers.ErrEqualQuietHours):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrInvalidTimezone):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, validate.ErrInvalidCharacters):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, printers.ErrNotFound):
		writeErrorResponse(w, http.StatusNotFound, err.Error())
	default:
		h.logger.Error("internal server error", "error", err)
		writeErrorResponse(w, http.StatusInternalServerError, "internal server error")
	}
}
