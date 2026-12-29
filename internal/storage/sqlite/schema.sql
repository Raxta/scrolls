CREATE TABLE IF NOT EXISTS entities (
    uid               TEXT PRIMARY KEY,
    project_id        TEXT NOT NULL,
    type              TEXT NOT NULL,
    local_id          TEXT NOT NULL,
    title             TEXT NOT NULL,
    status            TEXT NOT NULL,
    priority          TEXT,
    assignee          TEXT,
    requires_evidence INTEGER NOT NULL DEFAULT 0,
    external_source   TEXT,
    external_id       TEXT,
    file_path         TEXT NOT NULL UNIQUE,
    revision          TEXT NOT NULL,
    mtime_ns          INTEGER NOT NULL,
    frontmatter_json  TEXT NOT NULL,
    body_md           TEXT NOT NULL,
    created_at        TEXT NOT NULL,
    updated_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_entities_project_type_status
    ON entities(project_id, type, status);

CREATE TABLE IF NOT EXISTS entity_tags (
    entity_uid TEXT NOT NULL REFERENCES entities(uid) ON DELETE CASCADE,
    tag        TEXT NOT NULL,
    PRIMARY KEY (entity_uid, tag)
);

CREATE INDEX IF NOT EXISTS idx_entity_tags_tag
    ON entity_tags(tag, entity_uid);

CREATE TABLE IF NOT EXISTS entity_links (
    source_uid TEXT NOT NULL REFERENCES entities(uid) ON DELETE CASCADE,
    target_uid TEXT NOT NULL,
    link_type  TEXT NOT NULL,
    PRIMARY KEY (source_uid, target_uid, link_type)
);

CREATE INDEX IF NOT EXISTS idx_entity_links_target
    ON entity_links(target_uid);

CREATE TABLE IF NOT EXISTS project_aliases (
    project_id      TEXT NOT NULL,
    scope_source    TEXT NOT NULL,
    normalized_path TEXT NOT NULL,
    raw             TEXT NOT NULL,
    kind            TEXT NOT NULL,
    registered_by   TEXT NOT NULL,
    target_type     TEXT NOT NULL,
    target_uid      TEXT,
    view_uri        TEXT,
    revision        TEXT NOT NULL,
    reason          TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, scope_source, normalized_path),
    CHECK ((target_uid IS NULL) <> (view_uri IS NULL))
);

CREATE TABLE IF NOT EXISTS project_views (
    uri             TEXT PRIMARY KEY,
    project_id      TEXT NOT NULL,
    definition_json TEXT NOT NULL,
    revision        TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS entity_headings (
    entity_uid TEXT NOT NULL REFERENCES entities(uid) ON DELETE CASCADE,
    slug       TEXT NOT NULL,
    title      TEXT NOT NULL,
    line       INTEGER NOT NULL,
    PRIMARY KEY (entity_uid, slug)
);

-- Keep the lookup separate from its result. A later import can change the
-- target without changing the source, its revision or the original spelling.
CREATE TABLE IF NOT EXISTS link_occurrences (
    source_uid      TEXT NOT NULL REFERENCES entities(uid) ON DELETE CASCADE,
    ordinal         INTEGER NOT NULL,
    section         TEXT NOT NULL,
    worklog_idx     INTEGER NOT NULL,
    line            INTEGER NOT NULL,
    col             INTEGER NOT NULL,
    raw_text        TEXT NOT NULL,
    link_kind       TEXT NOT NULL,
    link_type       TEXT NOT NULL,
    lookup_kind     TEXT NOT NULL,
    lookup_key      TEXT NOT NULL,
    fragment        TEXT NOT NULL,
    target_uid      TEXT NOT NULL DEFAULT '',
    canonical_uri   TEXT NOT NULL DEFAULT '',
    resolved_by     TEXT NOT NULL DEFAULT '',
    broken          INTEGER NOT NULL DEFAULT 0,
    severity        TEXT NOT NULL DEFAULT '',
    reason          TEXT NOT NULL DEFAULT '',
    candidates_json TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (source_uid, ordinal)
);

CREATE INDEX IF NOT EXISTS idx_occurrences_edge
    ON link_occurrences(source_uid, target_uid, link_type, broken);

CREATE VIRTUAL TABLE IF NOT EXISTS entities_fts USING fts5(
    uid UNINDEXED,
    project_id UNINDEXED,
    type UNINDEXED,
    title,
    body_md,
    tokenize = 'unicode61'
);

CREATE TABLE IF NOT EXISTS ticket_artifacts (
    artifact_id   TEXT NOT NULL,
    ticket_uid    TEXT NOT NULL,
    project_id    TEXT NOT NULL,
    ticket_id     TEXT NOT NULL,
    filename      TEXT NOT NULL,
    rel_source    TEXT NOT NULL,
    kind          TEXT NOT NULL,
    mime_type     TEXT NOT NULL,
    size_bytes    INTEGER NOT NULL,
    sha256        TEXT NOT NULL,
    blob_path     TEXT NOT NULL,
    caption       TEXT NOT NULL,
    actor         TEXT NOT NULL,
    run_id        TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    PRIMARY KEY (project_id, artifact_id)
);

CREATE INDEX IF NOT EXISTS idx_ticket_artifacts_ticket
    ON ticket_artifacts(ticket_uid, created_at ASC);

CREATE INDEX IF NOT EXISTS idx_ticket_artifacts_source
    ON ticket_artifacts(project_id, rel_source);

CREATE INDEX IF NOT EXISTS idx_ticket_artifacts_uid
    ON ticket_artifacts(project_id || ':artifact:' || artifact_id);

-- JSON Pointer fragments from verified schema blobs. The JSON stays in the vault.
CREATE TABLE IF NOT EXISTS artifact_definitions (
    artifact_uid TEXT NOT NULL,
    pointer TEXT NOT NULL,
    PRIMARY KEY (artifact_uid, pointer)
);

-- Unavailable objects must be diagnosable, but never served as valid files.
CREATE TABLE IF NOT EXISTS artifact_issues (
    project_id  TEXT NOT NULL,
    artifact_id TEXT NOT NULL,
    rel_source  TEXT NOT NULL,
    reason      TEXT NOT NULL,
    PRIMARY KEY (project_id, artifact_id, rel_source)
);

CREATE TABLE IF NOT EXISTS validation_errors (
    file_path   TEXT PRIMARY KEY,
    error_code  TEXT NOT NULL,
    message     TEXT NOT NULL,
    detected_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS audit_events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp    TEXT NOT NULL,
    actor        TEXT NOT NULL,
    role         TEXT NOT NULL,
    run_id       TEXT NOT NULL,
    action       TEXT NOT NULL,
    entity_uid   TEXT NOT NULL,
    prev_rev     TEXT,
    new_rev      TEXT,
    details_json TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_audit_entity ON audit_events(entity_uid, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_run_id ON audit_events(run_id, id ASC);
