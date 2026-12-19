-- Jobs submitted via the Kafka request topic publish their result to the
-- response topic once finished. reply marks such jobs; reply_sent_at is NULL
-- until the result was published, so a lost publish is retried.
ALTER TABLE download_job ADD COLUMN reply boolean NOT NULL DEFAULT false;
ALTER TABLE download_job ADD COLUMN reply_sent_at timestamptz;

CREATE INDEX download_job_pending_reply_idx ON download_job (start_date) WHERE reply AND reply_sent_at IS NULL;
