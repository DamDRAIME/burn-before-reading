-- ============================================================
-- Seed data for local development
-- Run top to bottom on a freshly migrated database.
-- ============================================================

-- -- Reset (optional) -----------------------------------------
-- Wipes all data and restarts messages.sequence_number at 1.

TRUNCATE messages, user_sessions, user_printers, users, printers, printer_join_tokens RESTART IDENTITY CASCADE;

-- -- Printers -------------------------------------------------
-- Fixed IDs so the rows below (and manual API calls) can reference them.
--   Alice: no quiet hours, so claims always work (use it to test the printer flow)
--   Bob:   overnight quiet hours (22:00-07:00, crosses midnight)
--   Carol: same-day quiet hours (12:00-13:00), silent for two weeks and reporting an error
-- Rendering: each printer uses another template, so the render worker exercises several;
-- Marc's printer takes 58 mm paper (384 dots), Carol's prints without dithering.
-- token_hash is sha256('bbr_printer_dev_<name>')

INSERT INTO printers (id, model, paper_width, template, dithering, recipient_name, quiet_start, quiet_end, timezone, error, created_at, last_heartbeat_at, token_hash) VALUES
    ('11111111-1111-1111-1111-111111111111', 'Epson TM-T20III', 576, 'receipt-short', TRUE,  'Alice and Dave', NULL,    NULL,   NULL, NULL,        NOW() - INTERVAL '30 days', NOW() - INTERVAL '10 seconds', sha256('bbr_printer_dev_alice')),
    ('22222222-2222-2222-2222-222222222222', 'Epson TM-T20III', 576, 'classic',       TRUE,  'Eve Office',           '22:00', '07:00', 'Europe/Brussels', NULL,        NOW() - INTERVAL '20 days', NOW() - INTERVAL '8 hours',    sha256('bbr_printer_dev_bob')),
    ('33333333-3333-3333-3333-333333333333', 'Star TSP143',     576, 'ticket',        FALSE, 'Frank',         '12:00', '13:00', 'Europe/Brussels', 'paper jam', NOW() - INTERVAL '60 days', NOW() - INTERVAL '14 days',    sha256('bbr_printer_dev_carol')),
    ('44444444-4444-4444-4444-444444444444', 'Rongta RT-20',    384, 'poster',        TRUE,  'Marc',          '12:00', '13:00', 'Europe/Brussels', NULL,        NOW() - INTERVAL '60 days', NOW() - INTERVAL '14 days',    sha256('bbr_printer_dev_marc'));

-- -- Users ----------------------------------------------------
--   Dave:  active session, may send to his printer and Marc's printer
--   Eve:   active session, may send to her printer, Alice/Dave's, and Marc's printer
--   Frank: one revoked session, may send to his printer and Marc's printer
--   Grace: invited, invite not claimed yet (claim it with bbr_invite_dev_grace), may send to Alice/Dave's printer
--   Marc:  active session, may send to his printer only
--   Heidi: active session, member of Alice/Dave's printer only (removing her revokes her sessions);
--          she signed up with a join token from Dave
--   Ivan:  admin, active session, member of Eve's office printer (admins need a printer to keep their sessions)
-- Admins: Dave and Ivan (is_admin = TRUE)
-- Names are unique per printer (case-insensitive), not globally.

INSERT INTO users (id, name, is_admin, invite_hash, invite_expires_at, created_at) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', 'Dave',  TRUE, NULL,                            NULL,                      NOW() - INTERVAL '25 days'),
    ('aaaaaaaa-0000-0000-0000-000000000002', 'Eve',   FALSE, NULL,                            NULL,                      NOW() - INTERVAL '15 days'),
    ('aaaaaaaa-0000-0000-0000-000000000003', 'Frank', FALSE, NULL,                            NULL,                      NOW() - INTERVAL '40 days'),
    ('aaaaaaaa-0000-0000-0000-000000000004', 'Grace', FALSE, sha256('bbr_invite_dev_grace'),  NOW() + INTERVAL '2 days', NOW() - INTERVAL '1 hour'),
    ('aaaaaaaa-0000-0000-0000-000000000005', 'Marc',  FALSE, NULL,                            NULL,                      NOW() - INTERVAL '1 hour'),
    ('aaaaaaaa-0000-0000-0000-000000000006', 'Heidi', FALSE, NULL,                            NULL,                      NOW() - INTERVAL '2 hours'),
    ('aaaaaaaa-0000-0000-0000-000000000007', 'Ivan',  TRUE,  NULL,                            NULL,                      NOW() - INTERVAL '50 days');

INSERT INTO user_printers (user_id, printer_id, role) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', '11111111-1111-1111-1111-111111111111', 'owner'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '11111111-1111-1111-1111-111111111111', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '22222222-2222-2222-2222-222222222222', 'owner'),
    ('aaaaaaaa-0000-0000-0000-000000000003', '33333333-3333-3333-3333-333333333333', 'owner'),
    ('aaaaaaaa-0000-0000-0000-000000000004', '11111111-1111-1111-1111-111111111111', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000005', '44444444-4444-4444-4444-444444444444', 'owner'),
    ('aaaaaaaa-0000-0000-0000-000000000001', '44444444-4444-4444-4444-444444444444', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '44444444-4444-4444-4444-444444444444', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000003', '44444444-4444-4444-4444-444444444444', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000006', '11111111-1111-1111-1111-111111111111', 'member'),
    ('aaaaaaaa-0000-0000-0000-000000000007', '22222222-2222-2222-2222-222222222222', 'member');

-- token_hash is sha256('bbr_session_dev_<name>')
INSERT INTO user_sessions (id, user_id, device_name, token_hash, created_at, revoked_at) VALUES
    ('cccccccc-0000-0000-0000-000000000001', 'aaaaaaaa-0000-0000-0000-000000000001', 'Dave''s phone',   sha256('bbr_session_dev_dave'),  NOW() - INTERVAL '25 days', NULL),
    ('cccccccc-0000-0000-0000-000000000002', 'aaaaaaaa-0000-0000-0000-000000000002', 'Eve''s laptop',   sha256('bbr_session_dev_eve'),   NOW() - INTERVAL '15 days', NULL),
    ('cccccccc-0000-0000-0000-000000000003', 'aaaaaaaa-0000-0000-0000-000000000003', 'Old tablet',      sha256('bbr_session_dev_frank'), NOW() - INTERVAL '40 days', NOW() - INTERVAL '10 days'),
    ('cccccccc-0000-0000-0000-000000000005', 'aaaaaaaa-0000-0000-0000-000000000005', 'Marc''s desktop', sha256('bbr_session_dev_marc'),  NOW() - INTERVAL '1 hour',  NULL),
    ('cccccccc-0000-0000-0000-000000000006', 'aaaaaaaa-0000-0000-0000-000000000006', 'Heidi''s phone',  sha256('bbr_session_dev_heidi'), NOW() - INTERVAL '2 hours', NULL),
    ('cccccccc-0000-0000-0000-000000000007', 'aaaaaaaa-0000-0000-0000-000000000007', 'Ivan''s laptop',   sha256('bbr_session_dev_ivan'),  NOW() - INTERVAL '50 days', NULL);

-- -- Printer join tokens --------------------------------------
-- token_hash is sha256('bbr_join_dev_<name>'); created_by NULL = created by the admin.
--   marc:  pending, created by Marc for his printer (sign up with it, or redeem it from a session)
--   heidi: used by Heidi to sign up on Alice/Dave's printer, created by Dave (its owner)
--   eve:   revoked, created by the admin for Eve's office printer

INSERT INTO printer_join_tokens (id, printer_id, created_by, used_by, token_hash, created_at, expires_at, used_at, revoked_at) VALUES
    ('dddddddd-0000-0000-0000-000000000001', '44444444-4444-4444-4444-444444444444', 'aaaaaaaa-0000-0000-0000-000000000005', NULL,                                   sha256('bbr_join_dev_marc'),  NOW() - INTERVAL '10 minutes', NOW() + INTERVAL '2 days',            NULL,                       NULL),
    ('dddddddd-0000-0000-0000-000000000002', '11111111-1111-1111-1111-111111111111', 'aaaaaaaa-0000-0000-0000-000000000001', 'aaaaaaaa-0000-0000-0000-000000000006', sha256('bbr_join_dev_heidi'), NOW() - INTERVAL '3 hours',    NOW() + INTERVAL '2 days' - INTERVAL '3 hours', NOW() - INTERVAL '2 hours', NULL),
    ('dddddddd-0000-0000-0000-000000000003', '22222222-2222-2222-2222-222222222222', NULL,                                   NULL,                                   sha256('bbr_join_dev_eve'),   NOW() - INTERVAL '1 day',      NOW() + INTERVAL '1 day',             NULL,                       NOW() - INTERVAL '20 hours');

-- -- Messages -------------------------------------------------
-- sender_id is always set: the user, or the admin who sent it (source = 'admin', from Dave or Ivan).
-- The API derives sender_name from users.name.
-- Every web message targets a printer its sender is linked to in user_printers.
-- Admin messages skip moderation (moderated_at NULL) and may target any printer.
-- Timestamps follow the status lifecycle:
--   web:   submitted -> rendered (rendered_at) -> pending (moderated_at, auto) or awaiting_approval (flagged)
--          awaiting_approval -> pending or rejected (moderated_at, admin)
--   admin: submitted -> pending (rendered_at)
--   pending -> claimed (claimed_at, attempts + 1) -> printed (printed_at)
--   claimed -> pending (retry, attempts < 3) or failed (attempts >= 3), with last_error set
--   a render that can't succeed (unknown template, page too tall…) -> failed, with last_error set
--
-- No images here: a seed file can't hold the PNGs. So every message that needs one to move on is
-- seeded as 'submitted', and the render worker renders it as soon as the API starts:
--   - admin messages, and web messages already moderated (moderated_at set), go straight to pending;
--   - the other web messages go to rendered, then the review worker sends them to pending or awaiting_approval.
-- Without a renderer (RENDER_CHROME_URL unset) they stay submitted.
-- Printed, rejected and failed messages have no image either: their image route answers 404.
-- No claimed message: claim one with a printer token (POST /printer/messages/oldest/claim).

-- submitted, not moderated yet: the review worker decides once they are rendered
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', '203.0.113.10', 'web', 'Happy birthday Alice!',         'submitted', NOW() - INTERVAL '5 minutes', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.11', 'web', 'Can you pick up milk tonight?', 'submitted', NOW() - INTERVAL '3 minutes', '22222222-2222-2222-2222-222222222222'),
    ('aaaaaaaa-0000-0000-0000-000000000005', '203.0.113.30',  'web', 'Plant needs watering',          'submitted', NOW() - INTERVAL '8 minutes', '44444444-4444-4444-4444-444444444444'),
    ('aaaaaaaa-0000-0000-0000-000000000006', '203.0.113.31',  'web', E'Hi Alice & Dave!\nThanks for having me', 'submitted', NOW() - INTERVAL '6 minutes', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000003', '198.51.100.21', 'web', 'Lunch on Friday?',              'submitted', NOW() - INTERVAL '2 minutes', '44444444-4444-4444-4444-444444444444');

-- submitted, flagged by the moderation rules once rendered (a link, shouting): they end up awaiting_approval,
-- waiting for an admin to approve or reject them, with their image to look at
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.37',  'web', 'Holiday photos: https://example.com/album', 'submitted', NOW() - INTERVAL '4 minutes', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000003', '198.51.100.22', 'web', 'WHY IS NOBODY ANSWERING MY MESSAGES',       'submitted', NOW() - INTERVAL '7 minutes', '44444444-4444-4444-4444-444444444444');

-- More of them, so the approval queue shows each template and the other rules:
--   an email address on 576 dots (receipt-short), with the sender's location printed on the receipt;
--   an IBAN in a long message at the 10-line maximum (a tall receipt; the admin card scrolls);
--   repeated characters on the ticket template, block characters on the classic template;
--   a bare link (no "https://") in capitals on the 384-dot poster: under 70% uppercase, so only the link flag.
INSERT INTO messages (sender_id, sender_ip, sender_location, source, content, status, created_at, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.38',  'Ghent, BE', 'web', 'Write back at eve@example.com, my phone is dead',                    'submitted', NOW() - INTERVAL '9 minutes',  '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000006', '203.0.113.39',  NULL,        'web', E'Rent reminder for December\n\nPlease transfer to\nBE71 0961 2345 6769\nbefore Friday.\n\nGroceries: 42,50\nInternet: 30\nCleaning: 25\nThanks both!', 'submitted', NOW() - INTERVAL '11 minutes', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000003', '198.51.100.23', NULL,        'web', 'Call me back!!!!!!!!!!!!!!!!!!!!',                                    'submitted', NOW() - INTERVAL '12 minutes', '33333333-3333-3333-3333-333333333333'),
    ('aaaaaaaa-0000-0000-0000-000000000007', '203.0.113.40',  NULL,        'web', E'Office plan:\n┌────┬────┐\n│ me │you │\n└────┴────┘',                 'submitted', NOW() - INTERVAL '13 minutes', '22222222-2222-2222-2222-222222222222'),
    ('aaaaaaaa-0000-0000-0000-000000000005', '203.0.113.41',  'Lyon, FR',  'web', 'LOOK AT THIS AMAZING DEAL www.example.org/deal',                    'submitted', NOW() - INTERVAL '14 minutes', '44444444-4444-4444-4444-444444444444');

-- submitted, already approved (or sent by an admin): pending once rendered, then printed oldest first
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, moderated_at, moderated_by, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', '203.0.113.12', 'web',   'Good morning!',                'submitted', NOW() - INTERVAL '40 minutes', NOW() - INTERVAL '38 minutes', 'auto', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.13', 'web',   E'Dinner at 7?\nBring dessert', 'submitted', NOW() - INTERVAL '20 minutes', NOW() - INTERVAL '19 minutes', 'auto', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000001', '203.0.113.15', 'web',   'See you soon',                 'submitted', NOW() - INTERVAL '50 minutes', NOW() - INTERVAL '49 minutes', 'admin', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.16', 'web',   'Thinking of you',              'submitted', NOW() - INTERVAL '1 hour',     NOW() - INTERVAL '59 minutes', 'auto', '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000007', '127.0.0.1',    'admin', 'Maintenance tonight at 22:00', 'submitted', NOW() - INTERVAL '15 minutes', NULL,                         NULL,   '22222222-2222-2222-2222-222222222222'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.32', 'web',   'Coffee break?',                'submitted', NOW() - INTERVAL '30 minutes', NOW() - INTERVAL '28 minutes', 'auto', '44444444-4444-4444-4444-444444444444'),
    ('aaaaaaaa-0000-0000-0000-000000000007', '127.0.0.1',    'admin', 'Paper roll on its way',        'submitted', NOW() - INTERVAL '10 minutes', NULL,                         NULL,   '33333333-3333-3333-3333-333333333333');

-- submitted, retried: a previous print attempt failed but attempts < 3 (pending once rendered)
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, claimed_at, attempts, last_error, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', '127.0.0.1', 'admin', 'Retry me please', 'submitted', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '1 hour', 1, 'printer offline', '11111111-1111-1111-1111-111111111111');

-- printed: done
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, rendered_at, moderated_at, moderated_by, claimed_at, printed_at, attempts, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000001', '203.0.113.17', 'web',   'Welcome home!',          'printed', NOW() - INTERVAL '1 day',    NOW() - INTERVAL '1 day',    NOW() - INTERVAL '1 day',  'auto', NOW() - INTERVAL '23 hours', NOW() - INTERVAL '23 hours', 1, '11111111-1111-1111-1111-111111111111'),
    ('aaaaaaaa-0000-0000-0000-000000000007', '127.0.0.1',    'admin', 'Meeting moved to 3pm',   'printed', NOW() - INTERVAL '10 hours', NOW() - INTERVAL '10 hours', NULL,                     NULL,   NOW() - INTERVAL '9 hours',  NOW() - INTERVAL '9 hours',  2, '22222222-2222-2222-2222-222222222222'),
    ('aaaaaaaa-0000-0000-0000-000000000002', '203.0.113.33', 'web',   'Report is on your desk', 'printed', NOW() - INTERVAL '2 days',   NOW() - INTERVAL '2 days',   NOW() - INTERVAL '2 days', 'auto', NOW() - INTERVAL '2 days',   NOW() - INTERVAL '2 days',   1, '22222222-2222-2222-2222-222222222222'),
    ('aaaaaaaa-0000-0000-0000-000000000005', '203.0.113.34', 'web',   'Note to self: call mum', 'printed', NOW() - INTERVAL '3 days',   NOW() - INTERVAL '3 days',   NOW() - INTERVAL '3 days', 'auto', NOW() - INTERVAL '3 days',   NOW() - INTERVAL '3 days',   1, '44444444-4444-4444-4444-444444444444'),
    ('aaaaaaaa-0000-0000-0000-000000000001', '203.0.113.35', 'web',   'Nice desk, Marc!',       'printed', NOW() - INTERVAL '4 days',   NOW() - INTERVAL '4 days',   NOW() - INTERVAL '4 days', 'auto', NOW() - INTERVAL '4 days',   NOW() - INTERVAL '4 days',   1, '44444444-4444-4444-4444-444444444444'),
    ('aaaaaaaa-0000-0000-0000-000000000001', '127.0.0.1',    'admin', 'Server update done',     'printed', NOW() - INTERVAL '5 days',   NOW() - INTERVAL '5 days',   NULL,                     NULL,   NOW() - INTERVAL '5 days',   NOW() - INTERVAL '5 days',   1, '44444444-4444-4444-4444-444444444444');

-- rejected: flagged, then refused by an admin
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, rendered_at, moderated_at, moderated_by, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000003', '198.51.100.20', 'web', 'BUY CHEAP STUFF NOW!!!', 'rejected', NOW() - INTERVAL '3 hours',    NOW() - INTERVAL '3 hours',    NOW() - INTERVAL '2 hours',    'admin', '33333333-3333-3333-3333-333333333333'),
    ('aaaaaaaa-0000-0000-0000-000000000006', '203.0.113.36',  'web', 'aaaaaaaaaaaaaaaaaaaa',   'rejected', NOW() - INTERVAL '90 minutes', NOW() - INTERVAL '90 minutes', NOW() - INTERVAL '80 minutes', 'admin', '11111111-1111-1111-1111-111111111111');

-- failed: exhausted retries (attempts = maxAttempts = 3); requeue it with PATCH /admin/messages/{id}/requeue.
-- It has no image, so the requeue sends it back to submitted to be rendered again.
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, rendered_at, moderated_at, moderated_by, claimed_at, attempts, last_error, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000003', '203.0.113.19', 'web', 'This one never made it', 'failed', NOW() - INTERVAL '15 days', NOW() - INTERVAL '15 days', NOW() - INTERVAL '15 days', 'auto', NOW() - INTERVAL '15 days', 3, 'paper jam', '33333333-3333-3333-3333-333333333333');

-- failed at rendering: never rendered nor claimed (e.g. the printer had a template that was since removed).
-- Requeue it: it goes back to submitted and is rendered with the printer's current template.
INSERT INTO messages (sender_id, sender_ip, source, content, status, created_at, attempts, last_error, printer_id) VALUES
    ('aaaaaaaa-0000-0000-0000-000000000007', '127.0.0.1', 'admin', 'Printer moved to the kitchen', 'failed', NOW() - INTERVAL '6 days', 0, 'render: unknown template "fancy", expected one of: classic, dispatch, poster, receipt, receipt-short, ticket', '22222222-2222-2222-2222-222222222222');
