-- Define a trigger to automatically update the last_updated_at column before any update operation
CREATE OR REPLACE FUNCTION set_last_updated_at()
RETURNS TRIGGER AS $$
BEGIN
    NEW.last_updated_at = NOW();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- Printers Table

CREATE TABLE printers (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    model VARCHAR(50) NOT NULL,
    paper_width SMALLINT NOT NULL DEFAULT 576,
    template VARCHAR(30) NOT NULL DEFAULT 'classic',
    dithering BOOLEAN NOT NULL DEFAULT FALSE,

    recipient_name VARCHAR(20) NOT NULL,

    quiet_start TIME,
    quiet_end TIME,
    timezone TEXT,

    error TEXT,

    token_hash BYTEA UNIQUE,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_heartbeat_at TIMESTAMPTZ,

    CONSTRAINT printers_quiet_hours_check
        CHECK ((quiet_start IS NULL) = (quiet_end IS NULL)),
    
    CONSTRAINT printers_paper_width_check CHECK (
        paper_width IN (576, 512, 384)
    )
);

CREATE TRIGGER trg_printers_last_updated_at
    BEFORE UPDATE ON printers
    FOR EACH ROW
    WHEN ( -- To prevent unnecessary updates to last_updated_at at each heartbeat
        (OLD.model, OLD.recipient_name, OLD.quiet_start, OLD.quiet_end, OLD.timezone, OLD.paper_width, OLD.template, OLD.dithering)
        IS DISTINCT FROM
        (NEW.model, NEW.recipient_name, NEW.quiet_start, NEW.quiet_end, NEW.timezone, NEW.paper_width, NEW.template, NEW.dithering)
    )
    EXECUTE FUNCTION set_last_updated_at();

-- Users Table

CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),

    name VARCHAR(20) NOT NULL,

    is_admin BOOLEAN NOT NULL DEFAULT FALSE,

    invite_hash BYTEA UNIQUE,
    invite_expires_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT users_invite_check
        CHECK ((invite_hash IS NULL) = (invite_expires_at IS NULL))
);

CREATE TRIGGER trg_users_last_updated_at
    BEFORE UPDATE ON users
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION set_last_updated_at();

-- Users-Printers Table

CREATE TABLE user_printers (
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    printer_id UUID NOT NULL REFERENCES printers(id) ON DELETE CASCADE,

    role VARCHAR(20) NOT NULL DEFAULT 'member',

    CONSTRAINT user_printers_role_check CHECK (
        role IN (
            'member',
            'owner'
        )
    ),

    PRIMARY KEY (user_id, printer_id)
);

-- A printer can only have one owner
CREATE UNIQUE INDEX uq_user_printers_one_owner_per_printer
    ON user_printers (printer_id)
    WHERE role = 'owner';

-- A user can only own one printer
CREATE UNIQUE INDEX uq_user_printers_one_printer_per_owner
    ON user_printers (user_id)
    WHERE role = 'owner';

-- Users-Sessions Table

CREATE TABLE user_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,

    device_name VARCHAR(50) NOT NULL,

    token_hash BYTEA NOT NULL UNIQUE,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

-- Printer Join Tokens Table

CREATE TABLE printer_join_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    printer_id UUID NOT NULL REFERENCES printers(id) ON DELETE CASCADE,

    created_by UUID REFERENCES users(id) ON DELETE CASCADE, -- NULL for tokens created by Admin
    used_by UUID REFERENCES users(id) ON DELETE SET NULL,
    
    token_hash BYTEA NOT NULL UNIQUE, -- Effective while the user that created it still owns the printer.

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

CREATE INDEX idx_printer_join_tokens_printer
    ON printer_join_tokens (printer_id, created_at DESC);

-- Messages Table

CREATE TABLE messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    sequence_number BIGINT GENERATED ALWAYS AS IDENTITY UNIQUE,

    sender_id UUID NOT NULL REFERENCES users(id),
    sender_ip INET NOT NULL,
    sender_location TEXT,
    source VARCHAR(20) NOT NULL DEFAULT 'web',

    printer_id UUID NOT NULL REFERENCES printers(id),

    content TEXT NOT NULL,

    status VARCHAR(20) NOT NULL DEFAULT 'submitted',

    moderation_flags JSONB NOT NULL DEFAULT '[]',
    moderated_by VARCHAR(10),

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rendered_at TIMESTAMPTZ,
    moderated_at TIMESTAMPTZ,
    claimed_at TIMESTAMPTZ,
    printed_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    attempts SMALLINT NOT NULL DEFAULT 0,
    last_error TEXT,

    CONSTRAINT messages_status_check CHECK (
        status IN (
            'submitted',
            'rendered',
            'awaiting_approval',
            'pending',
            'claimed',
            'printed',
            'rejected',
            'failed'
        )
    ),

    CONSTRAINT messages_source_check CHECK (
        source IN (
            'admin',
            'web'
        )
    ),

    CONSTRAINT messages_moderated_by_check CHECK (
        moderated_by IN (
            'auto',
            'admin'
        )
    ),

    CONSTRAINT messages_moderation_flags_check CHECK (
        jsonb_typeof(moderation_flags) = 'array'
    )
);

CREATE INDEX idx_messages_pending
    ON messages (printer_id, created_at)
    WHERE status = 'pending';

CREATE INDEX idx_messages_awaiting_render
    ON messages (created_at)
    WHERE status = 'submitted';

CREATE INDEX idx_messages_awaiting_review
    ON messages (created_at)
    WHERE status = 'rendered';

CREATE INDEX idx_messages_awaiting_approval
    ON messages (created_at)
    WHERE status = 'awaiting_approval';

CREATE INDEX idx_messages_sender
    ON messages (sender_id, sequence_number);

CREATE TRIGGER trg_messages_last_updated_at
    BEFORE UPDATE ON messages
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION set_last_updated_at();

-- Renders Table

CREATE TABLE message_renders (
    message_id UUID PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,

    image BYTEA NOT NULL,
    width SMALLINT NOT NULL,
    template VARCHAR(30) NOT NULL,

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
