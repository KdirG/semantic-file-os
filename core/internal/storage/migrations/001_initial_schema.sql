-- Semantic File OS — Initial Hybrid Schema (SQLite + FTS5 + sqlite-vec)

CREATE TABLE IF NOT EXISTS watched_roots (
    id              INTEGER PRIMARY KEY,
    path            TEXT NOT NULL UNIQUE,
    is_network      INTEGER NOT NULL DEFAULT 0,
    poll_interval_s INTEGER NOT NULL DEFAULT 300,
    enabled         INTEGER NOT NULL DEFAULT 1,
    created_at      INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS files (
    id              INTEGER PRIMARY KEY,
    root_id         INTEGER NOT NULL REFERENCES watched_roots(id) ON DELETE CASCADE,
    path            TEXT NOT NULL UNIQUE,
    filename        TEXT NOT NULL,
    ext             TEXT NOT NULL,
    mime_type       TEXT NOT NULL DEFAULT '',
    size_bytes      INTEGER NOT NULL,
    mtime_ns        INTEGER NOT NULL,
    content_hash    TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending', -- pending | indexed | failed | missing
    ocr_used        INTEGER NOT NULL DEFAULT 0,
    page_count      INTEGER NOT NULL DEFAULT 0,
    error_message   TEXT,
    indexed_at      INTEGER,
    updated_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_files_hash   ON files(content_hash);
CREATE INDEX IF NOT EXISTS idx_files_status ON files(status);
CREATE INDEX IF NOT EXISTS idx_files_ext    ON files(ext);
CREATE INDEX IF NOT EXISTS idx_files_root   ON files(root_id);

CREATE TABLE IF NOT EXISTS chunks (
    id              INTEGER PRIMARY KEY,
    file_id         INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    chunk_index     INTEGER NOT NULL,
    page_num        INTEGER NOT NULL DEFAULT 0,
    char_start      INTEGER NOT NULL,
    char_end        INTEGER NOT NULL,
    filename        TEXT NOT NULL DEFAULT '',
    content         TEXT NOT NULL,
    UNIQUE(file_id, chunk_index)
);

CREATE INDEX IF NOT EXISTS idx_chunks_file ON chunks(file_id);

-- FTS5 External-Content Index (Turkish diacritics-aware via unicode61 remove_diacritics 2)
CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(
    content,
    filename,
    content='chunks',
    content_rowid='id',
    tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS chunks_ai AFTER INSERT ON chunks BEGIN
    INSERT INTO chunks_fts(rowid, content, filename)
    VALUES (new.id, new.content, new.filename);
END;

CREATE TRIGGER IF NOT EXISTS chunks_ad AFTER DELETE ON chunks BEGIN
    INSERT INTO chunks_fts(chunks_fts, rowid, content, filename)
    VALUES ('delete', old.id, old.content, old.filename);
END;

CREATE TRIGGER IF NOT EXISTS chunks_au AFTER UPDATE ON chunks BEGIN
    INSERT INTO chunks_fts(chunks_fts, rowid, content, filename)
    VALUES ('delete', old.id, old.content, old.filename);
    INSERT INTO chunks_fts(rowid, content, filename)
    VALUES (new.id, new.content, new.filename);
END;

-- Vector Indexes (sqlite-vec, 384-dim for multilingual-e5-small)
CREATE VIRTUAL TABLE IF NOT EXISTS vec_chunks USING vec0(
    chunk_id INTEGER PRIMARY KEY,
    embedding float[384] distance_metric=cosine
);

CREATE VIRTUAL TABLE IF NOT EXISTS vec_files USING vec0(
    file_id INTEGER PRIMARY KEY,
    embedding float[384] distance_metric=cosine
);

-- Virtual Semantic Folders
CREATE TABLE IF NOT EXISTS virtual_collections (
    id              INTEGER PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    kind            TEXT NOT NULL, -- auto_cluster | semantic_rule | manual
    seed_query      TEXT,
    centroid_blob   BLOB,
    threshold       REAL NOT NULL DEFAULT 0.72,
    created_at      INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS collection_files (
    collection_id   INTEGER NOT NULL REFERENCES virtual_collections(id) ON DELETE CASCADE,
    file_id         INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    score           REAL NOT NULL,
    is_manual       INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (collection_id, file_id)
);

-- Reversible Smart Rename History
CREATE TABLE IF NOT EXISTS rename_history (
    id              INTEGER PRIMARY KEY,
    file_id         INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    old_path        TEXT NOT NULL,
    new_path        TEXT NOT NULL,
    suggested_by    TEXT NOT NULL, -- heuristic | ollama | byok
    status          TEXT NOT NULL, -- applied | reverted
    applied_at      INTEGER NOT NULL,
    reverted_at     INTEGER
);

-- Exact & Semantic Near-Duplicate Pairs
CREATE TABLE IF NOT EXISTS duplicate_pairs (
    file_id_a       INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    file_id_b       INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    match_type      TEXT NOT NULL, -- exact_hash | semantic_near
    similarity      REAL NOT NULL,
    dismissed       INTEGER NOT NULL DEFAULT 0,
    detected_at     INTEGER NOT NULL,
    PRIMARY KEY (file_id_a, file_id_b),
    CHECK (file_id_a < file_id_b)
);
