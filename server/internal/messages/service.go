package messages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"bbr/internal/moderation"
	"bbr/internal/printers"
	"bbr/internal/render"
	"bbr/internal/validate"
)

var (
	ErrEmptyContent   = errors.New("content cannot be empty")
	ErrContentTooLong = errors.New("content exceeds maximum length")

	ErrNotFound      = errors.New("message not found")
	ErrInvalidStatus = errors.New("operation not allowed for the current message status")

	ErrInvalidStatusFilter = errors.New("invalid status filter")
	ErrInvalidOrder        = errors.New("invalid order")

	ErrMissingSender = errors.New("sender ID is required")

	ErrInQuietHours = errors.New("operation not allowed during quiet hours")
)

const (
	MaxContentLength     = 500
	ContentAllowNewLines = true
	ContentMaxNewLines   = 10
	renderTimeout        = 30 * time.Second
	llmClassifierTimeout = 30 * time.Second
)

type PrinterGetter interface {
	Get(ctx context.Context, id uuid.UUID) (*printers.Printer, error)
}

type PrinterAccessChecker interface {
	CanSend(ctx context.Context, userID, printerID uuid.UUID) (bool, error)
}

type Renderer interface {
	Render(ctx context.Context, params render.Params) (render.Result, error)
}

type Classifier interface {
	Classify(ctx context.Context, content string) (moderation.LLMResult, error)
}

type Service struct {
	store             Store
	printers          PrinterGetter
	access            PrinterAccessChecker
	renderer          Renderer
	renderWake        chan struct{}
	moderationEnabled atomic.Bool
	classifier        Classifier
	reviewWake        chan struct{}
	now               func() time.Time
}

func NewService(store Store, printers PrinterGetter, access PrinterAccessChecker, renderer Renderer, classifier Classifier) *Service {
	s := Service{
		store:      store,
		printers:   printers,
		access:     access,
		renderer:   renderer,
		classifier: classifier,
		renderWake: make(chan struct{}, 1), // buffered: Submit never waits on it
		reviewWake: make(chan struct{}, 1), // idem
		now:        time.Now,
	}
	s.moderationEnabled.Store(true)
	return &s
}

// -- Methods ----

type SubmitParams struct {
	PrinterID      uuid.UUID
	SenderID       uuid.UUID
	SenderIP       *net.IP
	SenderLocation *string
	Source         Source
	Content        string
}

func (s *Service) Submit(ctx context.Context, params SubmitParams) (*Message, error) {
	if params.SenderID == uuid.Nil {
		return nil, ErrMissingSender
	}
	if params.Source != SourceAdmin {
		canSend, err := s.access.CanSend(ctx, params.SenderID, params.PrinterID)
		if err != nil {
			return nil, err
		}
		if !canSend {
			return nil, printers.ErrNotFound
		}
	}

	sanitized_content := sanitizeString(params.Content, ContentAllowNewLines, ContentMaxNewLines)
	content, err := validate.RequiredString(sanitized_content, MaxContentLength, ErrEmptyContent, ErrContentTooLong, ContentAllowNewLines)
	if err != nil {
		return nil, err
	}

	messageParams := CreateParams{
		PrinterID:      params.PrinterID,
		SenderID:       params.SenderID,
		SenderIP:       params.SenderIP,
		SenderLocation: params.SenderLocation,
		Source:         params.Source,
		Content:        content,
		Status:         StatusSubmitted,
	}

	msg, err := s.store.Create(ctx, messageParams)
	if err != nil {
		return nil, err
	}

	wakeUp(s.renderWake)

	return msg, nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Message, error) {
	return s.store.Get(ctx, id)
}

func (s *Service) GetForSender(ctx context.Context, id, senderID uuid.UUID) (*Message, error) {
	return s.store.GetForSender(ctx, id, senderID)
}

func (s *Service) List(ctx context.Context, senderID *uuid.UUID, rawStatuses []string, rawOrder string, limit, offset int) ([]*Message, error) {
	if limit <= 0 || limit > 10 {
		limit = 10 // default limit
	}
	if offset < 0 {
		offset = 0 // default offset
	}

	order := OrderDescending
	if raw := strings.ToLower(strings.TrimSpace(rawOrder)); raw != "" {
		var ok bool
		if order, ok = ParseOrder(raw); !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidOrder, rawOrder)
		}
	}

	var statuses []Status
	for _, rawStatus := range rawStatuses {
		status, ok := ParseStatus(strings.TrimSpace(rawStatus))
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidStatusFilter, rawStatus)
		}
		statuses = append(statuses, status)
	}

	return s.store.List(ctx, ListParams{
		SenderID: senderID,
		Statuses: statuses,
		Order:    order,
		Limit:    limit,
		Offset:   offset,
	})
}

func (s *Service) GetRender(ctx context.Context, id uuid.UUID) (*Render, error) {
	return s.store.GetRender(ctx, id)
}

func (s *Service) GetRenderForSender(ctx context.Context, id, senderID uuid.UUID) (*Render, error) {
	return s.store.GetRenderForSender(ctx, id, senderID)
}

func (s *Service) Approve(ctx context.Context, id uuid.UUID) (*Message, error) {
	return s.store.TransitionStatus(ctx, id, StatusAwaitingApproval, StatusPending)
}

func (s *Service) Reject(ctx context.Context, id uuid.UUID) (*Message, error) {
	return s.store.TransitionStatus(ctx, id, StatusAwaitingApproval, StatusRejected)
}

func (s *Service) Requeue(ctx context.Context, id uuid.UUID) (*Message, error) {
	_, err := s.store.GetRender(ctx, id)
	if errors.Is(err, ErrNotFound) {
		msg, err := s.store.TransitionStatus(ctx, id, StatusFailed, StatusSubmitted)
		if err != nil {
			return nil, err
		}
		wakeUp(s.renderWake)
		return msg, nil
	}
	if err != nil {
		return nil, err
	}
	return s.store.TransitionStatus(ctx, id, StatusFailed, StatusPending)
}

func (s *Service) MarkAsPrinted(ctx context.Context, id, printerID uuid.UUID) (*Message, error) {
	return s.store.TransitionStatusForPrinter(ctx, id, StatusClaimed, StatusPrinted, printerID)
}

func (s *Service) MarkAsFailed(ctx context.Context, id, printerID uuid.UUID, errorMsg string) (*Message, error) {
	errorMsg = validate.ErrorText(errorMsg, validate.MaxErrorTextLength)
	return s.store.MarkAsFailed(ctx, id, printerID, errorMsg)
}

func (s *Service) ClaimOldest(ctx context.Context, printerID uuid.UUID) (*Message, []byte, error) {
	p, err := s.printers.Get(ctx, printerID)
	if err != nil {
		return nil, nil, err
	}

	if p.InQuietHours(s.now()) {
		return nil, nil, ErrInQuietHours
	}
	return s.store.ClaimOldest(ctx, printerID)
}

// -- Recovering stuck claims ----

// RunClaimReaper periodically returns messages whose claim is older than claimTimeout
// to the queue (or to failed after too many attempts), e.g. when a printer died mid-job.
// It runs once immediately, to recover claims left over from before a restart,
// then every interval until ctx is cancelled.
func (s *Service) RunClaimReaper(ctx context.Context, claimTimeout, interval time.Duration, logger *slog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		n, err := s.store.ReleaseStaleClaims(ctx, claimTimeout)
		switch {
		case ctx.Err() != nil:
			return // shutting down; the error, if any, is just the cancellation
		case err != nil:
			logger.Error("release stale claims", "error", err)
		case n > 0:
			logger.Info("released stale claims", "count", n)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// -- Render related ----

func (s *Service) render(ctx context.Context, msg *Message) error {
	p, err := s.printers.Get(ctx, msg.PrinterID)
	if err != nil {
		return err
	}
	tz := printers.DefaultTimezone
	if p.Timezone != nil {
		tz = *p.Timezone
	}
	location := ""
	if msg.SenderLocation != nil {
		location = *msg.SenderLocation
	}

	renderCtx, cancel := context.WithTimeout(ctx, renderTimeout)
	res, err := s.renderer.Render(renderCtx, render.Params{
		MessageID: msg.ID, SequenceNumber: msg.SequenceNumber,
		Content: msg.Content, Sender: msg.SenderName, Location: location, CreatedAt: msg.CreatedAt,
		Template: p.Template, Width: p.PaperWidth, Dithering: p.Dithering, Timezone: tz,
	})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // shutting down: the message stays submitted and is rendered after the restart
		}
		if isPermanentRenderError(err) {
			errMsg := validate.ErrorText("render: "+err.Error(), validate.MaxErrorTextLength)
			err = s.store.FailRender(ctx, msg.ID, errMsg)
			if errors.Is(err, ErrInvalidStatus) {
				return nil
			}
			return err
		}
		return err // browser down: stays submitted, retried at the next tick
	}

	to := StatusRendered
	if msg.Source == SourceAdmin || msg.ModeratedAt != nil { // admin message, or already moderated (re-render)
		to = StatusPending
	}
	err = s.store.SaveRender(ctx, msg.ID, Render{Image: res.Image, Width: res.Width, Template: p.Template}, to)
	if errors.Is(err, ErrInvalidStatus) {
		return nil // the message was rejected meanwhile (sender lost printer access)
	}
	if err != nil {
		return err
	}
	if to == StatusRendered {
		wakeUp(s.reviewWake)
	}
	return nil
}

// isPermanentRenderError reports whether rendering this message again would fail the same way.
// Anything else (the browser is down or slow) is worth retrying.
func isPermanentRenderError(err error) bool {
	return errors.Is(err, render.ErrUnknownTemplate) || errors.Is(err, render.ErrInvalidWidth) ||
		errors.Is(err, render.ErrInvalidTimezone) || errors.Is(err, render.ErrPageTooTall)
}

// -- Review related ----

func (s *Service) review(ctx context.Context, msg *Message) error {
	if !s.moderationEnabled.Load() {
		flags := []moderation.Flag{{Code: moderation.ModerationDisabled, Detail: "moderation disabled by admin"}}
		_, err := s.store.ApplyReview(ctx, msg.ID, StatusPending, flags)
		if errors.Is(err, ErrInvalidStatus) {
			return nil
		}
		return err
	}

	flags := moderation.CheckRules(msg.Content)
	to := StatusAwaitingApproval
	if len(flags) == 0 {
		classifyCtx, cancel := context.WithTimeout(ctx, llmClassifierTimeout)
		res, err := s.classifier.Classify(classifyCtx, msg.Content)
		cancel()

		if err != nil {
			if ctx.Err() != nil {
				// Shutting down: leave the message in current status so that it can be picked up again.
				return ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("classifier timed out after %s", llmClassifierTimeout)
			}
			flags = []moderation.Flag{{Code: moderation.LLMUnavailable, Detail: err.Error()}}
		} else if res.Verdict == moderation.VerdictSafe {
			to = StatusPending
		} else {
			detail := "LLM classifier flagged content as " + string(res.Verdict) + ", with categories: " + strings.Join(res.Categories, " / ")
			flags = []moderation.Flag{{Code: moderation.LLMFlagged, Detail: detail}}
		}
	}
	_, err := s.store.ApplyReview(ctx, msg.ID, to, flags)
	if errors.Is(err, ErrInvalidStatus) {
		return nil // Admin acted first
	}
	return err
}

func (s *Service) SetModerationEnabled(ctx context.Context, enabled bool) {
	s.moderationEnabled.Store(enabled)
	wakeUp(s.reviewWake)
}

func (s *Service) ModerationEnabled() bool {
	return s.moderationEnabled.Load()
}

// -- Worker Helpers ----

// runQueueWorker drains a queue at startup, then whenever wake fires or interval passes.
func runQueueWorker(ctx context.Context, wake <-chan struct{}, interval time.Duration, drain func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C: // safety net, e.g. a wake-up was missed
		case <-wake:
		}
	}
}

// drainQueue handles messages with the given status oldest first until none
// are left. It stops at the first store error, so a database outage doesn't
// become a tight retry loop; the next wake-up or tick tries again.
func (s *Service) drainQueue(ctx context.Context, status Status, handle func(context.Context, *Message) error, logger *slog.Logger) {
	for ctx.Err() == nil {
		next, err := s.store.List(ctx, ListParams{
			Statuses: []Status{status},
			Order:    OrderAscending,
			Limit:    1,
		})
		if err != nil {
			if ctx.Err() == nil { // don't log the cancellation itself on shutdown
				logger.Error("drain queue for message with status", "status", status, "error", err)
			}
			return
		}
		if len(next) == 0 {
			return // queue empty
		}

		if err := handle(ctx, next[0]); err != nil {
			if ctx.Err() == nil { // don't log the cancellation itself on shutdown
				logger.Error("worker handling message", "id", next[0].ID, "status", status, "error", err)
			}
			return
		}
	}
}

// wakeUp signals a worker without ever blocking (the channel has room for one signal).
func wakeUp(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// -- Rendering ----

// RunRenderWorker renders submitted messages. It drains the queue once at
// startup (messages left over from a restart), then again whenever render
// or SetModerationEnabled signals renderWake or interval passes, until ctx is cancelled.
func (s *Service) RunRenderWorker(ctx context.Context, interval time.Duration, logger *slog.Logger) {
	runQueueWorker(ctx, s.renderWake, interval, func(ctx context.Context) {
		s.drainRenderQueue(ctx, logger)
	})
}

// drainRenderQueue renders submitted messages.
func (s *Service) drainRenderQueue(ctx context.Context, logger *slog.Logger) {
	s.drainQueue(ctx, StatusSubmitted, s.render, logger)
}

// -- Automated review ----

// RunReviewWorker processes web messages (already rendered) by running the
// moderation rules and the classifier on them. It drains the queue once at
// startup (messages left over from a restart), then again whenever Submit
// signals reviewWake or interval passes, until ctx is cancelled.
func (s *Service) RunReviewWorker(ctx context.Context, interval time.Duration, logger *slog.Logger) {
	runQueueWorker(ctx, s.reviewWake, interval, func(ctx context.Context) {
		s.drainReviewQueue(ctx, logger)
	})
}

// drainReviewQueue reviews rendered messages.
func (s *Service) drainReviewQueue(ctx context.Context, logger *slog.Logger) {
	s.drainQueue(ctx, StatusRendered, s.review, logger)
}
