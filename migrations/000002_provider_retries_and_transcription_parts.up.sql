ALTER TABLE processing_jobs
    ADD COLUMN transient_failures INTEGER NOT NULL DEFAULT 0 CHECK (transient_failures >= 0),
    ADD COLUMN provider_wait_failures INTEGER NOT NULL DEFAULT 0 CHECK (provider_wait_failures >= 0);

UPDATE processing_jobs
SET transient_failures = consecutive_failures;

CREATE TABLE transcription_parts (
    job_id BIGINT NOT NULL REFERENCES processing_jobs(id) ON DELETE CASCADE,
    part_number INTEGER NOT NULL CHECK (part_number > 0),
    start_seconds DOUBLE PRECISION NOT NULL CHECK (start_seconds >= 0),
    end_seconds DOUBLE PRECISION NOT NULL CHECK (end_seconds > start_seconds AND end_seconds - start_seconds <= 300),
    path TEXT NOT NULL,
    text TEXT,
    language TEXT,
    provider TEXT,
    model TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (job_id, part_number),
    CHECK (
        (text IS NULL AND language IS NULL AND provider IS NULL AND model IS NULL)
        OR (text IS NOT NULL AND language IS NOT NULL AND provider IS NOT NULL AND model IS NOT NULL)
    )
);
