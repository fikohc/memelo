DROP INDEX IF EXISTS ffmpeg_job_pending_reply_idx;
ALTER TABLE ffmpeg_job DROP COLUMN reply_sent_at;
ALTER TABLE ffmpeg_job DROP COLUMN reply;
