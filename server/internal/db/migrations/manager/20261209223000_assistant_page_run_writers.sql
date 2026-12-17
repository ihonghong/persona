-- Bind page writes to one exact scheduled run, not only a reused machine/session pair.
ALTER TABLE assistant_page_readings
    ADD COLUMN IF NOT EXISTS by_run_id text NOT NULL DEFAULT '';

ALTER TABLE assistant_page_versions
    ADD COLUMN IF NOT EXISTS by_run_id text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS assistant_page_readings_run ON assistant_page_readings (by_run_id);
CREATE INDEX IF NOT EXISTS assistant_page_versions_run ON assistant_page_versions (by_run_id);
