package messages

import (
	"bbr/internal/moderation"
	"net"
	"time"

	"github.com/google/uuid"
)

type Status string

const (
	StatusSubmitted        Status = "submitted"
	StatusRendered         Status = "rendered"
	StatusAwaitingApproval Status = "awaiting_approval"
	StatusRejected         Status = "rejected"
	StatusPending          Status = "pending"
	StatusClaimed          Status = "claimed"
	StatusPrinted          Status = "printed"
	StatusFailed           Status = "failed"
)

var validStatuses = map[Status]bool{
	StatusSubmitted:        true,
	StatusRendered:         true,
	StatusAwaitingApproval: true,
	StatusRejected:         true,
	StatusPending:          true,
	StatusClaimed:          true,
	StatusPrinted:          true,
	StatusFailed:           true,
}

func ParseStatus(value string) (Status, bool) {
	status := Status(value)
	return status, validStatuses[status]
}

type Source string

const (
	SourceAdmin Source = "admin"
	SourceWeb   Source = "web"
)

type Message struct {
	ID             uuid.UUID
	SequenceNumber int64

	SenderName     string
	SenderIP       *net.IP
	SenderLocation *string
	Source         Source

	Content string

	Status Status

	ModerationFlags []moderation.Flag
	ModeratedBy     *moderation.Moderator

	CreatedAt     time.Time
	RenderedAt    *time.Time
	ModeratedAt   *time.Time
	ClaimedAt     *time.Time
	PrintedAt     *time.Time
	LastUpdatedAt time.Time

	Attempts  int
	LastError *string

	PrinterID uuid.UUID
}

type Order string

const (
	OrderAscending  Order = "asc"
	OrderDescending Order = "desc"
)

func ParseOrder(value string) (Order, bool) {
	order := Order(value)
	return order, order == OrderAscending || order == OrderDescending
}
