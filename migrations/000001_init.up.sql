CREATE TABLE users (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    login TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE user_credentials (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    password_hash BYTEA NOT NULL,
    salt BYTEA NOT NULL,
    argon2_memory_kib INTEGER NOT NULL CHECK (argon2_memory_kib > 0),
    argon2_iterations INTEGER NOT NULL CHECK (argon2_iterations > 0),
    argon2_parallelism SMALLINT NOT NULL CHECK (argon2_parallelism > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX sessions_user_id_idx ON sessions(user_id);

CREATE TABLE upload_sessions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL,
    file_name TEXT NOT NULL,
    file_size BIGINT NOT NULL CHECK (file_size > 0 AND file_size <= 2147483648),
    part_size BIGINT NOT NULL CHECK (part_size > 0),
    part_count INTEGER NOT NULL CHECK (part_count BETWEEN 1 AND 128),
    checksum_sha256 BYTEA NOT NULL CHECK (length(checksum_sha256) = 32),
    status TEXT NOT NULL CHECK (status IN ('open', 'completed', 'expired')),
    completion_key TEXT,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ,
    UNIQUE (owner_id, idempotency_key),
    UNIQUE (id, completion_key)
);

CREATE TABLE upload_parts (
    upload_id BIGINT NOT NULL REFERENCES upload_sessions(id) ON DELETE CASCADE,
    part_number INTEGER NOT NULL CHECK (part_number > 0),
    size BIGINT NOT NULL CHECK (size >= 0),
    checksum_sha256 BYTEA NOT NULL CHECK (length(checksum_sha256) = 32),
    path TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (upload_id, part_number)
);

CREATE TABLE meetings (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    upload_id BIGINT NOT NULL UNIQUE REFERENCES upload_sessions(id),
    name TEXT NOT NULL,
    original_file_name TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX meetings_owner_created_idx ON meetings(owner_id, created_at DESC);

CREATE TABLE audio_assets (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    meeting_id BIGINT NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('original', 'normalized')),
    path TEXT NOT NULL UNIQUE,
    size BIGINT NOT NULL CHECK (size >= 0),
    checksum_sha256 BYTEA CHECK (checksum_sha256 IS NULL OR length(checksum_sha256) = 32),
    container TEXT,
    codec TEXT,
    track_count INTEGER,
    duration_seconds DOUBLE PRECISION CHECK (duration_seconds IS NULL OR duration_seconds >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (meeting_id, kind)
);

CREATE TABLE processing_jobs (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    meeting_id BIGINT NOT NULL UNIQUE REFERENCES meetings(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('queued', 'running', 'waiting', 'completed', 'failed')),
    stage TEXT NOT NULL CHECK (stage IN ('assembling', 'normalizing', 'transcribing', 'summarizing', 'completed', 'failed')),
    attempt INTEGER NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    consecutive_failures INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    reason_code TEXT,
    reason TEXT,
    next_attempt_at TIMESTAMPTZ,
    locked_by TEXT,
    locked_at TIMESTAMPTZ,
    lease_expires_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX processing_jobs_available_idx ON processing_jobs(status, next_attempt_at, created_at);
CREATE INDEX processing_jobs_lease_idx ON processing_jobs(lease_expires_at);

CREATE TABLE transcriptions (
    meeting_id BIGINT PRIMARY KEY REFERENCES meetings(id) ON DELETE CASCADE,
    text TEXT NOT NULL,
    language TEXT NOT NULL,
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX transcriptions_fts_idx ON transcriptions USING GIN (to_tsvector('russian', text));

CREATE TABLE summaries (
    meeting_id BIGINT PRIMARY KEY REFERENCES meetings(id) ON DELETE CASCADE,
    text TEXT NOT NULL,
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX summaries_fts_idx ON summaries USING GIN (to_tsvector('russian', text));

CREATE TABLE summary_parts (
    job_id BIGINT NOT NULL REFERENCES processing_jobs(id) ON DELETE CASCADE,
    round INTEGER NOT NULL CHECK (round >= 0),
    part_number INTEGER NOT NULL CHECK (part_number > 0),
    source_start BIGINT NOT NULL CHECK (source_start >= 0),
    source_end BIGINT NOT NULL CHECK (source_end >= source_start),
    text TEXT NOT NULL,
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (job_id, round, part_number)
);

CREATE TABLE provider_states (
    provider TEXT PRIMARY KEY,
    blocked_until TIMESTAMPTZ,
    reason_code TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
