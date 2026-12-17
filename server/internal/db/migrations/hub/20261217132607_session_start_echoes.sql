-- A successful session start has a transcript correlation, but no ordinary send claim.
CREATE TABLE IF NOT EXISTS session_start_echoes (
    machine_id text NOT NULL,
    session_id text NOT NULL,
    client_msg_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    echo jsonb NOT NULL CHECK (
        jsonb_typeof(echo) = 'object'
        AND (echo->'session_start' = 'true'::jsonb) IS TRUE
        AND (echo->>'session_id' = session_id) IS TRUE
        AND (echo->>'client_msg_id' = client_msg_id) IS TRUE
    ),
    PRIMARY KEY (machine_id, session_id, client_msg_id)
);
CREATE INDEX IF NOT EXISTS session_start_echoes_created ON session_start_echoes (created_at);
