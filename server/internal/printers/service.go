package printers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"bbr/internal/token"
	"bbr/internal/validate"
)

var (
	ErrEmptyModel   = errors.New("model cannot be empty")
	ErrModelTooLong = errors.New("model exceeds maximum length")

	ErrInvalidPaperWidth = errors.New("paper width must be 384, 512 or 576 dots")

	ErrEmptyTemplate   = errors.New("template cannot be empty")
	ErrInvalidTemplate = errors.New("template not available for the given paper width")

	ErrEmptyRecipientName   = errors.New("recipient name cannot be empty")
	ErrRecipientNameTooLong = errors.New("recipient name exceeds maximum length")

	ErrInvalidQuietHours = errors.New("quiet hours must have both start and end times")
	ErrEqualQuietHours   = errors.New("quiet start and end times cannot be equal")
	ErrInvalidTimezone   = errors.New("invalid timezone")

	ErrInvalidToken = errors.New("invalid printer token")

	ErrNotFound = errors.New("printer not found")
)

// PaperWidths are the supported paper widths in dots (same list as printers_paper_width_check).
var PaperWidths = []int{384, 512, 576}

const (
	MaxModelLength         = 50
	MaxRecipientNameLength = 20
	DefaultTimezone        = "Europe/Brussels"
)

type TemplateLister interface {
	Templates(width int) []string
}

type Service struct {
	store          Store
	templateLister TemplateLister
}

func NewService(store Store, templateLister TemplateLister) *Service {
	return &Service{store: store, templateLister: templateLister}
}

// -- Methods ----

func (s *Service) Create(ctx context.Context, params CreateParams) (*Printer, string, error) {

	model, err := validate.RequiredString(params.Model, MaxModelLength, ErrEmptyModel, ErrModelTooLong, false)
	if err != nil {
		return nil, "", err
	}

	if err := s.validateRendering(params.PaperWidth, params.Template); err != nil {
		return nil, "", err
	}

	recipientName, err := validate.RequiredString(params.RecipientName, MaxRecipientNameLength, ErrEmptyRecipientName, ErrRecipientNameTooLong, false)
	if err != nil {
		return nil, "", err
	}

	if (params.QuietStart == nil && params.QuietEnd != nil) || (params.QuietStart != nil && params.QuietEnd == nil) {
		return nil, "", ErrInvalidQuietHours
	}
	if params.QuietStart != nil && params.QuietEnd != nil && *params.QuietStart == *params.QuietEnd {
		return nil, "", ErrEqualQuietHours
	}

	var timezone *string
	if params.QuietStart != nil {
		tz, ok := normalizeTimezone(params.Timezone)
		if !ok {
			return nil, "", ErrInvalidTimezone
		}
		timezone = &tz
	}

	t, hash := token.Generate(token.PrinterPrefix)

	printerParams := CreateParams{
		Model:         model,
		PaperWidth:    params.PaperWidth,
		Template:      params.Template,
		Dithering:     params.Dithering,
		RecipientName: recipientName,
		QuietStart:    params.QuietStart,
		QuietEnd:      params.QuietEnd,
		Timezone:      timezone,
		TokenHash:     hash,
	}

	printer, err := s.store.Create(ctx, printerParams)
	if err != nil {
		return nil, "", err
	}

	return printer, t, nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Printer, error) {
	return s.store.Get(ctx, id)
}

func (s *Service) List(ctx context.Context, limit, offset int) ([]*Printer, error) {
	if limit <= 0 || limit > 10 {
		limit = 10 // default limit
	}
	if offset < 0 {
		offset = 0 // default offset
	}
	return s.store.List(ctx, limit, offset)
}

func (s *Service) ListForUser(ctx context.Context, userID uuid.UUID) ([]*Printer, error) {
	return s.store.ListForUser(ctx, userID)
}

func (s *Service) GetStats(ctx context.Context, id uuid.UUID) (*PrinterStats, error) {
	return s.store.GetStats(ctx, id)
}

func (s *Service) Heartbeat(ctx context.Context, id uuid.UUID, errorMsg *string) error {
	if errorMsg != nil {
		cleaned := validate.ErrorText(*errorMsg, validate.MaxErrorTextLength)
		if cleaned == "" {
			errorMsg = nil
		} else {
			errorMsg = &cleaned
		}
	}
	return s.store.Heartbeat(ctx, id, errorMsg)
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, params UpdateParams) (*Printer, error) {
	model, err := validate.OptionalString(params.Model, MaxModelLength, ErrEmptyModel, ErrModelTooLong, false)
	if err != nil {
		return nil, err
	}

	recipientName, err := validate.OptionalString(params.RecipientName, MaxRecipientNameLength, ErrEmptyRecipientName, ErrRecipientNameTooLong, false)
	if err != nil {
		return nil, err
	}

	if params.PaperWidth != nil || params.Template != nil {
		current, err := s.store.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		width := current.PaperWidth
		if params.PaperWidth != nil {
			width = *params.PaperWidth
		}
		template := current.Template
		if params.Template != nil {
			template = *params.Template
		}
		if err := s.validateRendering(width, template); err != nil {
			return nil, err
		}
	}

	return s.store.Update(ctx, id, UpdateParams{
		Model:         model,
		PaperWidth:    params.PaperWidth,
		Template:      params.Template,
		Dithering:     params.Dithering,
		RecipientName: recipientName,
	})
}

func (s *Service) SetQuietHours(ctx context.Context, id uuid.UUID, params QuietHoursParams) (*Printer, error) {
	timezone, ok := normalizeTimezone(params.Timezone)
	if !ok {
		return nil, ErrInvalidTimezone
	}

	if params.QuietStart == nil || params.QuietEnd == nil {
		return nil, ErrInvalidQuietHours
	}
	if *params.QuietStart == *params.QuietEnd {
		return nil, ErrEqualQuietHours
	}

	return s.store.SetQuietHours(ctx, id, QuietHoursParams{
		QuietStart: params.QuietStart,
		QuietEnd:   params.QuietEnd,
		Timezone:   &timezone,
	})
}

func (s *Service) ClearQuietHours(ctx context.Context, id uuid.UUID) (*Printer, error) {
	return s.store.SetQuietHours(ctx, id, QuietHoursParams{
		QuietStart: nil,
		QuietEnd:   nil,
		Timezone:   nil,
	})
}

// -- Authentication and Token Management --

func (s *Service) Authenticate(ctx context.Context, gotToken string) (uuid.UUID, error) {
	if !strings.HasPrefix(gotToken, string(token.PrinterPrefix)) {
		return uuid.Nil, ErrInvalidToken
	}

	id, err := s.store.GetIDByTokenHash(ctx, token.Hash(gotToken))
	if errors.Is(err, ErrNotFound) {
		return uuid.Nil, ErrInvalidToken
	}
	if err != nil {
		return uuid.Nil, err
	}

	return id, nil
}

func (s *Service) RotateToken(ctx context.Context, id uuid.UUID) (string, error) {
	token, hash := token.Generate(token.PrinterPrefix)
	if err := s.store.SetTokenHash(ctx, id, hash); err != nil {
		return "", err
	}

	return token, nil
}

// -- Helper Functions --

// validateRendering checks a paper width and a template together: a template can exist for one width only.
func (s *Service) validateRendering(width int, template string) error {
	if !slices.Contains(PaperWidths, width) {
		return ErrInvalidPaperWidth
	}
	if template == "" {
		return ErrEmptyTemplate
	}
	available := s.templateLister.Templates(width)
	if !slices.Contains(available, template) {
		return fmt.Errorf("%w: expected one of %s", ErrInvalidTemplate, strings.Join(available, ", "))
	}
	return nil
}
