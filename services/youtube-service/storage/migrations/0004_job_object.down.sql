DROP INDEX IF EXISTS download_job_uncleaned_idx;

ALTER TABLE download_job ADD COLUMN s3_ids jsonb NOT NULL DEFAULT '[]';

UPDATE download_job j
SET s3_ids = o.paths
FROM (SELECT job_id, jsonb_agg(path ORDER BY created_at) AS paths FROM job_object GROUP BY job_id) o
WHERE o.job_id = j.id;

UPDATE download_job SET status = 'cleaned' WHERE cleaned;

ALTER TABLE download_job DROP COLUMN s3_path, DROP COLUMN cleaned, DROP COLUMN finished_at;
DROP TABLE job_object;
