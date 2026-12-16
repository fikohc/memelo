-- Download jobs shared by all youtube-service pods. A pod claims a job with a
-- lease (locked_by/locked_until) and renews it with heartbeats while running,
-- so the job of a crashed pod is taken over once its lease expires.
CREATE TABLE download_job (
    id           uuid PRIMARY KEY,
    url          text        NOT NULL,
    -- created | completed | failed | cleaned
    status       text        NOT NULL,
    start_date   timestamptz NOT NULL DEFAULT now(),
    -- < 0: never expires
    ttl_seconds  bigint      NOT NULL,
    -- temp-bucket paths of the downloaded objects
    s3_ids       jsonb       NOT NULL DEFAULT '[]',
    mime_type    text        NOT NULL DEFAULT '',
    error        text        NOT NULL DEFAULT '',
    locked_by    text,
    locked_until timestamptz
);

CREATE INDEX download_job_status_start_date_idx ON download_job (status, start_date);
