package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"bbr/internal/messages"
	"bbr/internal/moderation"
	"bbr/internal/printers"
)

type MessageStore struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

func NewMessageStore(pool *pgxpool.Pool, logger *slog.Logger) *MessageStore {
	return &MessageStore{pool: pool, logger: logger}
}

// Compile-time check to ensure MessageStore implements the messages.Store interface
var _ messages.Store = (*MessageStore)(nil)

type transition struct {
	from messages.Status
	to   messages.Status
}

// transitionSetFragment maps a status transition (from -> to) to a SET fragment.
// Column names can't be bound as query parameters, so they come only from this fixed map.
var transitionSetFragment = map[transition]string{
	{messages.StatusRendered, messages.StatusPending}:          "moderated_at = NOW(), moderated_by = 'admin'",
	{messages.StatusRendered, messages.StatusRejected}:         "moderated_at = NOW(), moderated_by = 'admin'",
	{messages.StatusAwaitingApproval, messages.StatusPending}:  "moderated_at = NOW(), moderated_by = 'admin'",
	{messages.StatusAwaitingApproval, messages.StatusRejected}: "moderated_at = NOW(), moderated_by = 'admin'",
	{messages.StatusClaimed, messages.StatusPrinted}:           "printed_at = NOW()",
	// submitted → rendered: set by the render worker directly via SaveRender
	// pending → claimed: set by the claim endpoint directly > ClaimOldest
	// failed  → pending (requeue): nothing
}

// maxAttempts is the number of print attempts after which a failed message is no longer retried.
const maxAttempts = 3

const messageColumns = `
	id,
	sequence_number,
	(SELECT u.name FROM users u WHERE u.id = messages.sender_id) AS sender_name,
	sender_ip,
	sender_location,
	source,
	printer_id,
	content,
	status,
	moderation_flags,
	moderated_by,
	created_at,
	rendered_at,
	moderated_at,
	claimed_at,
	printed_at,
	last_updated_at,
	attempts,
	last_error
`

// scanMessage scans the columns of messageColumns, then any extra columns into extra.
func scanMessage(row pgx.Row, extra ...any) (messages.Message, error) {
	var msg messages.Message

	dest := []any{
		&msg.ID,
		&msg.SequenceNumber,
		&msg.SenderName,
		&msg.SenderIP,
		&msg.SenderLocation,
		&msg.Source,
		&msg.PrinterID,
		&msg.Content,
		&msg.Status,
		&msg.ModerationFlags,
		&msg.ModeratedBy,
		&msg.CreatedAt,
		&msg.RenderedAt,
		&msg.ModeratedAt,
		&msg.ClaimedAt,
		&msg.PrintedAt,
		&msg.LastUpdatedAt,
		&msg.Attempts,
		&msg.LastError,
	}

	err := row.Scan(append(dest, extra...)...)

	return msg, err
}

// resolveNoRowsUpdated is called when a conditional update on a message matched no rows,
// to distinguish a missing message (i.e.: wrong ID) from one whose current status didn't allow the update.
// The check runs separately from the update, so it may not reflect the exact state at update time;
// this is harmless as it only picks which error to report.
func (s *MessageStore) resolveNoRowsUpdated(ctx context.Context, id uuid.UUID, printerID *uuid.UUID, errorPrefix string) error {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE id = $1 AND ($2::uuid IS NULL OR printer_id = $2))`, id, printerID).Scan(&exists)
	if err != nil {
		return fmt.Errorf("%s: %w", errorPrefix, err)
	}
	if !exists {
		return messages.ErrNotFound
	}
	return messages.ErrInvalidStatus
}

func (s *MessageStore) Create(ctx context.Context, params messages.CreateParams) (*messages.Message, error) {

	row := s.pool.QueryRow(
		ctx,
		`INSERT INTO messages (sender_id, sender_ip, sender_location, source, content, status, printer_id) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+messageColumns,
		params.SenderID,
		params.SenderIP,
		params.SenderLocation,
		params.Source,
		params.Content,
		params.Status,
		params.PrinterID,
	)

	msg, err := scanMessage(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // foreign_key_violation
			return nil, printers.ErrNotFound
		}
		return nil, fmt.Errorf("insert message: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) Get(ctx context.Context, id uuid.UUID) (*messages.Message, error) {
	row := s.pool.QueryRow(
		ctx,
		`SELECT `+messageColumns+` FROM messages WHERE id = $1`,
		id,
	)

	msg, err := scanMessage(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, messages.ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get message by id: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) GetForSender(ctx context.Context, id, senderID uuid.UUID) (*messages.Message, error) {
	row := s.pool.QueryRow(
		ctx,
		`SELECT `+messageColumns+` FROM messages WHERE id = $1 AND sender_id = $2`,
		id,
		senderID,
	)

	msg, err := scanMessage(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, messages.ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("get message for sender: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) TransitionStatus(ctx context.Context, id uuid.UUID, from, to messages.Status) (*messages.Message, error) {
	return s.transitionStatus(ctx, id, from, to, nil)
}

func (s *MessageStore) TransitionStatusForPrinter(ctx context.Context, id uuid.UUID, from, to messages.Status, printerID uuid.UUID) (*messages.Message, error) {
	return s.transitionStatus(ctx, id, from, to, &printerID)
}

func (s *MessageStore) transitionStatus(ctx context.Context, id uuid.UUID, from, to messages.Status, printerID *uuid.UUID) (*messages.Message, error) {
	// Determine the SET fragment for the timestamp column to set based on the target status
	setFragment := ""
	if fragment, ok := transitionSetFragment[transition{from: from, to: to}]; ok {
		setFragment += ", " + fragment
	}

	// Compare and swap in one atomic operation to ensure the status transition is safe and prevent race conditions
	row := s.pool.QueryRow(
		ctx,
		`UPDATE messages SET status = $1`+setFragment+` WHERE id = $2 AND status = $3 AND ($4::uuid IS NULL OR printer_id = $4) RETURNING `+messageColumns,
		to,
		id,
		from,
		printerID,
	)

	msg, err := scanMessage(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, s.resolveNoRowsUpdated(ctx, id, printerID, "transition message status")
	}

	if err != nil {
		return nil, fmt.Errorf("transition message status: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) SaveRender(ctx context.Context, id uuid.UUID, img messages.Render, to messages.Status) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(
			ctx,
			`UPDATE messages SET status = $1, rendered_at = NOW() WHERE id = $2 AND status = $3`,
			to,
			id,
			messages.StatusSubmitted,
		)
		if err != nil {
			return fmt.Errorf("save render: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return s.resolveNoRowsUpdated(ctx, id, nil, "save render")
		}

		// ON CONFLICT: a re-render replaces the previous image.
		_, err = tx.Exec(
			ctx,
			`INSERT INTO message_renders (message_id, image, width, template)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (message_id) DO UPDATE SET image = EXCLUDED.image, width = EXCLUDED.width, template = EXCLUDED.template, created_at = NOW()`,
			id,
			img.Image,
			img.Width,
			img.Template,
		)
		if err != nil {
			return fmt.Errorf("save render: %w", err)
		}

		return nil
	})
}

func (s *MessageStore) FailRender(ctx context.Context, id uuid.UUID, errMsg string) error {
	tag, err := s.pool.Exec(
		ctx,
		`UPDATE messages SET status = $1, last_error = $2 WHERE id = $3 AND status = $4`,
		messages.StatusFailed,
		errMsg,
		id,
		messages.StatusSubmitted,
	)
	if err != nil {
		return fmt.Errorf("fail render: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return s.resolveNoRowsUpdated(ctx, id, nil, "fail render")
	}
	return nil
}

func (s *MessageStore) GetRender(ctx context.Context, id uuid.UUID) (*messages.Render, error) {
	var r messages.Render
	err := s.pool.QueryRow(
		ctx,
		`SELECT image, width, template FROM message_renders WHERE message_id = $1`,
		id,
	).Scan(&r.Image, &r.Width, &r.Template)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, messages.ErrNotFound
		}
		return nil, fmt.Errorf("get render: %w", err)
	}
	return &r, nil
}

func (s *MessageStore) GetRenderForSender(ctx context.Context, id, senderID uuid.UUID) (*messages.Render, error) {
	var r messages.Render
	err := s.pool.QueryRow(
		ctx,
		`SELECT mr.image, mr.width, mr.template
		FROM message_renders mr
		JOIN messages m ON m.id = mr.message_id
		WHERE mr.message_id = $1 AND m.sender_id = $2`,
		id,
		senderID,
	).Scan(&r.Image, &r.Width, &r.Template)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, messages.ErrNotFound
		}
		return nil, fmt.Errorf("get render: %w", err)
	}
	return &r, nil
}

func (s *MessageStore) ApplyReview(ctx context.Context, id uuid.UUID, to messages.Status, flags []moderation.Flag) (*messages.Message, error) {
	row := s.pool.QueryRow(
		ctx,
		`UPDATE messages
		SET status = $1::text,
			moderated_by = CASE WHEN $1 = $2 THEN $3 END,
			moderation_flags = moderation_flags || COALESCE($4::jsonb, '[]'),
			moderated_at = CASE WHEN $1 = $2 THEN NOW() END
		WHERE id = $5 AND status = $6
		RETURNING `+messageColumns,
		to,
		messages.StatusPending,
		moderation.ModeratorAuto,
		flags,
		id,
		messages.StatusRendered,
	)

	msg, err := scanMessage(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, s.resolveNoRowsUpdated(ctx, id, nil, "apply auto review")
	}

	if err != nil {
		return nil, fmt.Errorf("apply auto review: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) List(ctx context.Context, params messages.ListParams) ([]*messages.Message, error) {
	rows, err := s.pool.Query(
		ctx,
		`SELECT `+messageColumns+` FROM messages
		WHERE ($1::uuid IS NULL OR sender_id = $1)
			AND ($2::text[] IS NULL OR status = ANY($2))
		ORDER BY sequence_number `+string(params.Order)+` LIMIT $3 OFFSET $4`,
		params.SenderID,
		params.Statuses,
		params.Limit,
		params.Offset,
	)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()

	msgs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*messages.Message, error) {
		msg, err := scanMessage(row)
		return &msg, err
	})
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}

	return msgs, nil
}

func (s *MessageStore) MarkAsFailed(ctx context.Context, id uuid.UUID, printerID uuid.UUID, errMsg string) (*messages.Message, error) {
	row := s.pool.QueryRow(
		ctx,
		`UPDATE messages
		SET status = CASE WHEN attempts < $1 THEN $2 ELSE $3 END,
			last_error = $4
		WHERE id = $5 AND status = $6 AND printer_id = $7
		RETURNING `+messageColumns,
		maxAttempts,
		messages.StatusPending,
		messages.StatusFailed,
		errMsg,
		id,
		messages.StatusClaimed,
		printerID,
	)

	msg, err := scanMessage(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, s.resolveNoRowsUpdated(ctx, id, &printerID, "failed message")
	}

	if err != nil {
		return nil, fmt.Errorf("failed message: %w", err)
	}

	return &msg, nil
}

func (s *MessageStore) ClaimOldest(ctx context.Context, printerID uuid.UUID) (*messages.Message, []byte, error) {
	row := s.pool.QueryRow(
		ctx,
		`
		WITH beat AS (
			UPDATE printers SET last_heartbeat_at = NOW() WHERE id = $1
		), claimed AS (
			UPDATE messages
			SET status = $2,
				claimed_at = NOW(),
				attempts = attempts + 1
			WHERE id = (
				SELECT m.id
				FROM messages m
				WHERE m.status = $3
					AND m.printer_id = $1
					AND EXISTS (SELECT 1 FROM message_renders r WHERE r.message_id = m.id)
				ORDER BY created_at ASC
				LIMIT 1
				FOR UPDATE SKIP LOCKED
			)
			RETURNING `+messageColumns+`
		)
		SELECT claimed.*, r.image FROM claimed JOIN message_renders r ON r.message_id = claimed.id`,
		printerID,
		messages.StatusClaimed,
		messages.StatusPending,
	)

	var image []byte
	msg, err := scanMessage(row, &image)

	if errors.Is(err, pgx.ErrNoRows) {
		// No pending message available (or all candidates are currently locked by other claimers).
		return nil, nil, messages.ErrNotFound
	}

	if err != nil {
		return nil, nil, fmt.Errorf("claim oldest message: %w", err)
	}

	return &msg, image, nil
}

// ReleaseStaleClaims returns messages that have been claimed for longer than timeout to the queue,
// or marks them failed once maxAttempts is reached (attempts was already incremented by the claim).
// The cutoff is computed by the database (NOW()), so it doesn't depend on the API server's clock.
// It returns the number of messages released.
func (s *MessageStore) ReleaseStaleClaims(ctx context.Context, timeout time.Duration) (int64, error) {
	tag, err := s.pool.Exec(
		ctx,
		`UPDATE messages
		SET status = CASE WHEN attempts < $1 THEN $2 ELSE $3 END,
			last_error = 'claim timed out'
		WHERE status = $4
			AND claimed_at < NOW() - make_interval(secs => $5)`,
		maxAttempts,
		messages.StatusPending,
		messages.StatusFailed,
		messages.StatusClaimed,
		timeout.Seconds(),
	)
	if err != nil {
		return 0, fmt.Errorf("release stale claims: %w", err)
	}

	return tag.RowsAffected(), nil
}
