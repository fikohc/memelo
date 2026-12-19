DROP INDEX IF EXISTS download_job_pending_reply_idx;
ALTER TABLE download_job DROP COLUMN reply_sent_at;
ALTER TABLE download_job DROP COLUMN reply;
