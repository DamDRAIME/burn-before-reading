package messages

import (
	"bbr/internal/moderation"
	"context"
	"net"
	"time"

	"github.com/google/uuid"
)

type Store interface {
	Create(ctx context.Context, params CreateParams) (*Message, error)

	Get(ctx context.Context, id uuid.UUID) (*Message, error)

	GetForSender(ctx context.Context, id, senderID uuid.UUID) (*Message, error)

	TransitionStatus(ctx context.Context, id uuid.UUID, from, to Status) (*Message, error)

	TransitionStatusForPrinter(ctx context.Context, id uuid.UUID, from, to Status, printerID uuid.UUID) (*Message, error)

	SaveRender(ctx context.Context, id uuid.UUID, img Render, to Status) error

	FailRender(ctx context.Context, id uuid.UUID, errMsg string) error

	GetRender(ctx context.Context, id uuid.UUID) (*Render, error)

	GetRenderForSender(ctx context.Context, id, senderID uuid.UUID) (*Render, error)

	ApplyReview(ctx context.Context, id uuid.UUID, to Status, flags []moderation.Flag) (*Message, error)

	List(ctx context.Context, params ListParams) ([]*Message, error)

	MarkAsFailed(ctx context.Context, id, printerID uuid.UUID, errMsg string) (*Message, error)

	ClaimOldest(ctx context.Context, printerID uuid.UUID) (*Message, []byte, error)

	ReleaseStaleClaims(ctx context.Context, timeout time.Duration) (int64, error)
}

type CreateParams struct {
	PrinterID      uuid.UUID
	SenderID       uuid.UUID
	SenderIP       *net.IP
	SenderLocation *string
	Source         Source
	Content        string
	Status         Status
}

type ListParams struct {
	SenderID *uuid.UUID
	Statuses []Status
	Order    Order
	Limit    int
	Offset   int
}

type Render struct {
	Image    []byte
	Width    int
	Template string
}
