CREATE TABLE IF NOT EXISTS assistant_space_docs (
    slug                  text PRIMARY KEY CHECK (slug ~ '^[a-z][a-z0-9-]{1,31}$'),
    content               text NOT NULL CHECK (octet_length(content) <= 65536),
    digest                text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    epoch                 text NOT NULL CHECK (epoch ~ '^[0-9a-f]{32}$'),
    revision              bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    source_origin         text NOT NULL DEFAULT 'template'
                          CHECK (source_origin IN ('template', 'imported_node', 'human_edit', 'state_update')),
    imported_from_machine text NOT NULL DEFAULT '',
    imported_at           timestamptz,
    updated_at            timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS assistant_space_doc_history (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    slug       text NOT NULL CHECK (slug ~ '^[a-z][a-z0-9-]{1,31}$'),
    revision   bigint NOT NULL CHECK (revision >= 1),
    content    text NOT NULL CHECK (octet_length(content) <= 65536),
    digest     text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    actor      text NOT NULL DEFAULT ''
               CHECK (actor IN ('', 'import', 'human', 'state', 'reconcile')),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS assistant_space_doc_history_slug_rev
    ON assistant_space_doc_history (slug, revision DESC, id DESC);

CREATE TABLE IF NOT EXISTS assistant_space_node_sync (
    slug       text NOT NULL CHECK (slug ~ '^[a-z][a-z0-9-]{1,31}$'),
    machine_id text NOT NULL CHECK (machine_id <> ''),
    digest     text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    synced_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (slug, machine_id)
);
