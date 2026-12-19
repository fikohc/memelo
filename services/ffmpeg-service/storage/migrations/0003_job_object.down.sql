DROP INDEX IF EXISTS ffmpeg_job_uncleaned_idx;

ALTER TABLE ffmpeg_job ADD COLUMN s3_ids jsonb NOT NULL DEFAULT '[]';

UPDATE ffmpeg_job j
SET s3_ids = o.paths
FROM (SELECT job_id, jsonb_agg(path ORDER BY created_at) AS paths FROM job_object GROUP BY job_id) o
WHERE o.job_id = j.id;

UPDATE ffmpeg_job SET status = 'cleaned' WHERE cleaned;

ALTER TABLE ffmpeg_job DROP COLUMN cleaned, DROP COLUMN finished_at;

DROP TABLE job_object;
