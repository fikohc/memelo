-- The temp-bucket objects a job owns (its Telegram file upload), recorded
-- before the upload, so a crash after it never leaks the object. All of them
-- are internal (export = false): storage-service has read the upload before
-- the job finishes, so they are deleted once the job is finished.
-- reserved -> deleted
CREATE TABLE job_object (
    path       text        PRIMARY KEY,
    job_id     uuid        NOT NULL REFERENCES telegram_job (id) ON DELETE CASCADE,
    state      text        NOT NULL,
    export     boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX job_object_job_idx ON job_object (job_id);

-- cleaned: all the job's objects are deleted. Only cleaned jobs are purged.
ALTER TABLE telegram_job ADD COLUMN cleaned boolean NOT NULL DEFAULT false;

CREATE INDEX telegram_job_uncleaned_idx ON telegram_job (updated_at) WHERE status IN ('done', 'failed') AND NOT cleaned;

-- Uploads of unfinished jobs made before the ledger existed. Finished jobs
-- deleted theirs already.
INSERT INTO job_object (path, job_id, state)
SELECT input_s3_path, id, 'reserved' FROM telegram_job
WHERE source = 'telegram_file' AND input_s3_path <> '' AND status NOT IN ('done', 'failed')
ON CONFLICT (path) DO NOTHING;

UPDATE telegram_job SET cleaned = true WHERE status IN ('done', 'failed');
