DROP INDEX IF EXISTS telegram_job_uncleaned_idx;
ALTER TABLE telegram_job DROP COLUMN IF EXISTS cleaned;
DROP TABLE IF EXISTS job_object;
