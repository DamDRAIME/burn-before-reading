package web

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"bbr/internal/messages"
	"bbr/internal/moderation"
	"bbr/internal/printers"
	"bbr/internal/validate"
)

type MessagesHandler struct {
	service *messages.Service
	logger  *slog.Logger
}

func NewMessagesHandler(service *messages.Service, logger *slog.Logger) *MessagesHandler {
	return &MessagesHandler{service: service, logger: logger}
}

// -- Routes ----

// RegisterAdminRoutes registers routes mounted under /admin (behind RequireAdminToken).
func (h *MessagesHandler) RegisterAdminRoutes(r chi.Router) {
	r.Get("/messages", h.list(func(http.ResponseWriter, *http.Request) (*uuid.UUID, bool) {
		return nil, true
	}, func(msg *messages.Message) any {
		return toMessageAdminResponse(msg)
	}))
	r.Post("/messages", h.submitByAdmin)
	r.Get("/messages/{id}", h.get)
	r.Get("/messages/{id}/image", h.getRender)
	r.Patch("/messages/{id}/approve", h.approve)
	r.Patch("/messages/{id}/reject", h.reject)
	r.Patch("/messages/{id}/requeue", h.requeue)
	r.Get("/moderation", h.isModerationEnabled)
	r.Put("/moderation", h.setModeration)
}

// RegisterPrinterRoutes registers routes mounted under /printer (behind RequirePrinterToken).
func (h *MessagesHandler) RegisterPrinterRoutes(r chi.Router) {
	r.Post("/messages/oldest/claim", h.claimOldest)
	r.Patch("/messages/{id}/printed", h.markAsPrinted)
	r.Patch("/messages/{id}/failed", h.markAsFailed)
}

// RegisterUserRoutes registers routes mounted under /user (behind RequireUserToken).
func (h *MessagesHandler) RegisterUserRoutes(r chi.Router) {
	r.Get("/messages", h.list(func(w http.ResponseWriter, r *http.Request) (*uuid.UUID, bool) {
		id, ok := requireUserID(w, r, h.logger)
		return &id, ok
	}, func(msg *messages.Message) any {
		return toMessagePublicResponse(msg)
	}))
	r.Post("/messages", h.submit)
	r.Get("/messages/{id}", h.getForSender)
	r.Get("/messages/{id}/image", h.getRenderForSender)
}

// -- Requests ----

type messageCreateRequest struct {
	PrinterID string `json:"printer_id"`
	Content   string `json:"content"`
}

// -- Response ----

type messagePublicResponse struct {
	ID             uuid.UUID  `json:"id"`
	SequenceNumber int64      `json:"sequence_number"`
	SenderName     string     `json:"sender_name"`
	Source         string     `json:"source"`
	PrinterID      uuid.UUID  `json:"printer_id"`
	Content        string     `json:"content"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	RenderedAt     *time.Time `json:"rendered_at"`
	ModeratedAt    *time.Time `json:"moderated_at"`
	ClaimedAt      *time.Time `json:"claimed_at"`
	PrintedAt      *time.Time `json:"printed_at"`
	LastUpdatedAt  time.Time  `json:"last_updated_at"`
}

type messagePrinterResponse struct {
	ID             uuid.UUID `json:"id"`
	SequenceNumber int64     `json:"sequence_number"`
	SenderName     string    `json:"sender_name"`
	SenderLocation *string   `json:"sender_location"`
	Source         string    `json:"source"`
	PrinterID      uuid.UUID `json:"printer_id"`
	Content        string    `json:"content"`
	CreatedAt      time.Time `json:"created_at"`
}

type messageClaimedResponse struct {
	messagePrinterResponse
	Image []byte `json:"image"`
}

type messageAdminResponse struct {
	ID              uuid.UUID             `json:"id"`
	SequenceNumber  int64                 `json:"sequence_number"`
	SenderName      string                `json:"sender_name"`
	SenderIP        *net.IP               `json:"sender_ip"`
	SenderLocation  *string               `json:"sender_location"`
	Source          string                `json:"source"`
	PrinterID       uuid.UUID             `json:"printer_id"`
	Content         string                `json:"content"`
	Status          string                `json:"status"`
	ModerationFlags []moderation.Flag     `json:"moderation_flags"`
	ModeratedBy     *moderation.Moderator `json:"moderated_by"`
	CreatedAt       time.Time             `json:"created_at"`
	RenderedAt      *time.Time            `json:"rendered_at"`
	ModeratedAt     *time.Time            `json:"moderated_at"`
	ClaimedAt       *time.Time            `json:"claimed_at"`
	PrintedAt       *time.Time            `json:"printed_at"`
	LastUpdatedAt   time.Time             `json:"last_updated_at"`
	Attempts        int                   `json:"attempts"`
	LastError       *string               `json:"last_error"`
}

// -- Handlers ----

// -- Mix Group Handlers ----

func (h *MessagesHandler) list(
	scope func(http.ResponseWriter, *http.Request) (*uuid.UUID, bool),
	toResponse func(*messages.Message) any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// scope writes its own error response when it returns ok=false
		senderID, ok := scope(w, r)
		if !ok {
			return
		}
		limit, offset, ok := parsePaginationParams(w, r)
		if !ok {
			return
		}

		var statuses []string
		for _, v := range r.URL.Query()["status"] {
			statuses = append(statuses, strings.Split(v, ",")...)
		}

		order := r.URL.Query().Get("order")

		msgs, err := h.service.List(r.Context(), senderID, statuses, order, limit, offset)
		if err != nil {
			h.handleError(w, err)
			return
		}

		writeJSONResponse(w, http.StatusOK, mapSlice(msgs, toResponse))
	}
}

// -- Admin Handlers ----

func (h *MessagesHandler) submitByAdmin(w http.ResponseWriter, r *http.Request) {
	senderID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}

	var req messageCreateRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	senderIP := requestIP(r)

	printerID, err := uuid.Parse(req.PrinterID)
	if err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid printer ID")
		return
	}

	submitParams := messages.SubmitParams{
		PrinterID:      printerID,
		SenderID:       senderID,
		SenderIP:       &senderIP,
		SenderLocation: ClientLocation(r),
		Source:         messages.SourceAdmin,
		Content:        req.Content,
	}

	msg, err := h.service.Submit(r.Context(), submitParams)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusCreated, toMessageAdminResponse(msg))
}

func (h *MessagesHandler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	msg, err := h.service.Get(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessageAdminResponse(msg))
}

func (h *MessagesHandler) getRender(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	render, err := h.service.GetRender(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(render.Image)
}

func (h *MessagesHandler) approve(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	msg, err := h.service.Approve(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessageAdminResponse(msg))
}

func (h *MessagesHandler) reject(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	msg, err := h.service.Reject(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessageAdminResponse(msg))
}

// Doesn't reset `Attempts` so history is preserved and failed messages get one more try
func (h *MessagesHandler) requeue(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	msg, err := h.service.Requeue(r.Context(), id)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessageAdminResponse(msg))
}

func (h *MessagesHandler) isModerationEnabled(w http.ResponseWriter, r *http.Request) {
	enabled := h.service.ModerationEnabled()
	writeJSONResponse(w, http.StatusOK, map[string]bool{"enabled": enabled})
}

func (h *MessagesHandler) setModeration(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Enabled == nil {
		writeErrorResponse(w, http.StatusBadRequest, `"enabled" is required`)
		return
	}

	adminID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}
	if !*req.Enabled {

		h.logger.Warn("moderation disabled", "admin_id", adminID)

	} else {
		h.logger.Info("moderation enabled", "admin_id", adminID)
	}

	h.service.SetModerationEnabled(r.Context(), *req.Enabled)
	writeJSONResponse(w, http.StatusOK, map[string]bool{"enabled": *req.Enabled})
}

// -- Printer Handlers ----

func (h *MessagesHandler) claimOldest(w http.ResponseWriter, r *http.Request) {
	printerID, ok := requirePrinterID(w, r, h.logger)
	if !ok {
		return
	}

	msg, img, err := h.service.ClaimOldest(r.Context(), printerID)
	if err != nil {
		if errors.Is(err, messages.ErrNotFound) {
			w.WriteHeader(http.StatusNoContent) // Queue is empty
			return
		}
		if errors.Is(err, messages.ErrInQuietHours) {
			w.WriteHeader(http.StatusNoContent) // Operation not allowed during quiet hours
			return
		}
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessageClaimedResponse(msg, img))
}

func (h *MessagesHandler) markAsPrinted(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	printerID, ok := requirePrinterID(w, r, h.logger)
	if !ok {
		return
	}

	msg, err := h.service.MarkAsPrinted(r.Context(), id, printerID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessagePrinterResponse(msg))
}

func (h *MessagesHandler) markAsFailed(w http.ResponseWriter, r *http.Request) {
	printerID, ok := requirePrinterID(w, r, h.logger)
	if !ok {
		return
	}

	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	var req struct {
		ErrorMsg string `json:"error"`
	}
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	msg, err := h.service.MarkAsFailed(r.Context(), id, printerID, req.ErrorMsg)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessagePrinterResponse(msg))
}

// -- User Handlers ----

func (h *MessagesHandler) submit(w http.ResponseWriter, r *http.Request) {
	senderID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}

	var req messageCreateRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid request body")
		return
	}

	senderIP := requestIP(r)

	printerID, err := uuid.Parse(req.PrinterID)
	if err != nil {
		writeErrorResponse(w, http.StatusBadRequest, "invalid printer ID")
		return
	}

	submitParams := messages.SubmitParams{
		PrinterID:      printerID,
		SenderID:       senderID,
		SenderIP:       &senderIP,
		SenderLocation: ClientLocation(r),
		Source:         messages.SourceWeb,
		Content:        req.Content,
	}

	msg, err := h.service.Submit(r.Context(), submitParams)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusCreated, toMessagePublicResponse(msg))
}

func (h *MessagesHandler) getForSender(w http.ResponseWriter, r *http.Request) {
	senderID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}

	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	msg, err := h.service.GetForSender(r.Context(), id, senderID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	writeJSONResponse(w, http.StatusOK, toMessagePublicResponse(msg))
}

func (h *MessagesHandler) getRenderForSender(w http.ResponseWriter, r *http.Request) {
	senderID, ok := requireUserID(w, r, h.logger)
	if !ok {
		return
	}
	id, ok := parseUUIDParam(w, r, "id", "invalid message ID")
	if !ok {
		return
	}

	render, err := h.service.GetRenderForSender(r.Context(), id, senderID)
	if err != nil {
		h.handleError(w, err)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(render.Image)
}

// -- Mappers ----

func toMessagePublicResponse(msg *messages.Message) messagePublicResponse {

	return messagePublicResponse{
		ID:             msg.ID,
		SequenceNumber: msg.SequenceNumber,
		SenderName:     msg.SenderName,
		Source:         string(msg.Source),
		PrinterID:      msg.PrinterID,
		Content:        msg.Content,
		Status:         string(msg.Status),
		CreatedAt:      msg.CreatedAt,
		RenderedAt:     msg.RenderedAt,
		ModeratedAt:    msg.ModeratedAt,
		ClaimedAt:      msg.ClaimedAt,
		PrintedAt:      msg.PrintedAt,
		LastUpdatedAt:  msg.LastUpdatedAt,
	}
}

func toMessagePrinterResponse(msg *messages.Message) messagePrinterResponse {
	return messagePrinterResponse{
		ID:             msg.ID,
		SequenceNumber: msg.SequenceNumber,
		SenderName:     msg.SenderName,
		SenderLocation: msg.SenderLocation,
		Source:         string(msg.Source),
		PrinterID:      msg.PrinterID,
		Content:        msg.Content,
		CreatedAt:      msg.CreatedAt,
	}
}

func toMessageClaimedResponse(msg *messages.Message, img []byte) messageClaimedResponse {
	return messageClaimedResponse{
		messagePrinterResponse: toMessagePrinterResponse(msg),
		Image:                  img,
	}
}

func toMessageAdminResponse(msg *messages.Message) messageAdminResponse {
	return messageAdminResponse{
		ID:              msg.ID,
		SequenceNumber:  msg.SequenceNumber,
		SenderName:      msg.SenderName,
		SenderIP:        msg.SenderIP,
		SenderLocation:  msg.SenderLocation,
		Source:          string(msg.Source),
		PrinterID:       msg.PrinterID,
		Content:         msg.Content,
		Status:          string(msg.Status),
		ModerationFlags: msg.ModerationFlags,
		ModeratedBy:     msg.ModeratedBy,
		CreatedAt:       msg.CreatedAt,
		RenderedAt:      msg.RenderedAt,
		ModeratedAt:     msg.ModeratedAt,
		ClaimedAt:       msg.ClaimedAt,
		PrintedAt:       msg.PrintedAt,
		LastUpdatedAt:   msg.LastUpdatedAt,
		Attempts:        msg.Attempts,
		LastError:       msg.LastError,
	}
}

// -- Errors ----

func (h *MessagesHandler) handleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, messages.ErrEmptyContent):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrContentTooLong):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrMissingSender):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, validate.ErrInvalidCharacters):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrNotFound), errors.Is(err, printers.ErrNotFound):
		writeErrorResponse(w, http.StatusNotFound, err.Error())
	case errors.Is(err, messages.ErrInvalidStatus):
		writeErrorResponse(w, http.StatusConflict, err.Error())
	case errors.Is(err, messages.ErrInvalidStatusFilter):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrInvalidOrder):
		writeErrorResponse(w, http.StatusBadRequest, err.Error())
	default:
		h.logger.Error("internal server error", "error", err)
		writeErrorResponse(w, http.StatusInternalServerError, "internal server error")
	}
}
