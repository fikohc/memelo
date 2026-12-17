-- ffmpeg jobs shared by all ffmpeg-service pods. A pod claims a job with a
-- lease (locked_by/locked_until) and renews it with heartbeats while running,
-- so the job of a crashed pod is taken over once its lease expires.
CREATE TABLE ffmpeg_job (
    id               uuid PRIMARY KEY,
    -- extract_thumbnail | convert_to_mp4 | slice_video
    action           text        NOT NULL,
    -- temp-bucket path of the input; owned by the caller, never deleted here
    input_s3_path    text        NOT NULL,
    -- slice_video only
    interval_seconds int         NOT NULL DEFAULT 0,
    overlap_seconds  int         NOT NULL DEFAULT 0,
    -- created | completed | failed | cleaned
    status           text        NOT NULL,
    start_date       timestamptz NOT NULL DEFAULT now(),
    -- < 0: never expires
    ttl_seconds      bigint      NOT NULL,
    -- runs of the job; one cut short by a graceful shutdown is not counted
    attempts         int         NOT NULL DEFAULT 0,
    -- temp-bucket paths of all output objects, deleted after the TTL
    s3_ids           jsonb       NOT NULL DEFAULT '[]',
    -- action output: output_s3_path, or slices for slice_video
    result           jsonb       NOT NULL DEFAULT '{}',
    error            text        NOT NULL DEFAULT '',
    locked_by        text,
    locked_until     timestamptz
);

CREATE INDEX ffmpeg_job_status_start_date_idx ON ffmpeg_job (status, start_date);
