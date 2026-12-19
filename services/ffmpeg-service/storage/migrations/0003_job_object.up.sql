-- The temp-bucket objects a job owns, recorded before each upload, so a crash
-- between the upload and the job's completion never leaks an object.
-- An internal object is used only by the job and is deleted once the job is
-- finished; an export object (export) is handed to the caller and deleted at
-- the job's end + TTL, or at once when the job failed.
-- reserved -> deleted
CREATE TABLE job_object (
    path       text        PRIMARY KEY,
    job_id     uuid        NOT NULL REFERENCES ffmpeg_job (id) ON DELETE CASCADE,
    state      text        NOT NULL,
    export     boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX job_object_job_idx ON job_object (job_id);

-- Outputs recorded on the job row so far (all export): still owned until the
-- job is cleaned.
INSERT INTO job_object (path, job_id, state, export)
SELECT DISTINCT ON (o.path) o.path, j.id, CASE WHEN j.status = 'cleaned' THEN 'deleted' ELSE 'reserved' END, true
FROM ffmpeg_job j, jsonb_array_elements_text(j.s3_ids) AS o(path)
ORDER BY o.path, j.start_date
ON CONFLICT (path) DO NOTHING;

ALTER TABLE ffmpeg_job DROP COLUMN s3_ids;

-- cleaned: all the job's objects are deleted. It replaces the 'cleaned'
-- status, so the status keeps the job's outcome. finished_at: when the job
-- completed or failed; its export objects are due at finished_at + TTL.
ALTER TABLE ffmpeg_job
    ADD COLUMN cleaned     boolean     NOT NULL DEFAULT false,
    ADD COLUMN finished_at timestamptz;

-- The outcome of a job cleaned before is lost: it becomes 'completed'.
UPDATE ffmpeg_job SET finished_at = start_date WHERE status IN ('completed', 'failed', 'cleaned');
UPDATE ffmpeg_job SET status = 'completed', cleaned = true WHERE status = 'cleaned';

CREATE INDEX ffmpeg_job_uncleaned_idx ON ffmpeg_job (start_date) WHERE NOT cleaned;
