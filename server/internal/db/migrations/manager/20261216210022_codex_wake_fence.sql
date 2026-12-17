-- The wake fence of a confirmed Codex goal resume outlives the manager process (#33849): the bare wait generation the
-- wake consumed and when the fence lapses, beside the session's recovery row. Expand only: an older manager neither
-- reads nor writes the columns, and its inserts take the defaults (no fence).
ALTER TABLE codex_wake_recovery
    ADD COLUMN IF NOT EXISTS fence_generation TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS fence_expires_at TIMESTAMPTZ NOT NULL DEFAULT 'epoch';
