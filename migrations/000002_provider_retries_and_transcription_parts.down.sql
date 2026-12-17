DROP TABLE transcription_parts;

UPDATE processing_jobs
SET consecutive_failures = transient_failures;

ALTER TABLE processing_jobs
    DROP COLUMN provider_wait_failures,
    DROP COLUMN transient_failures;
