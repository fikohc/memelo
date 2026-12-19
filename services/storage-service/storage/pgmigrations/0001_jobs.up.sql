-- Media jobs (create_meme, update_media, recompute_batch, recompute_item) shared by all
-- storage-service pods. A job is a state machine: status is its current
-- state. A pod runs a job's states under a lease (locked_by/locked_until),
-- renewed by heartbeats; every state write is fenced by version.
CREATE TABLE job (
    id              uuid PRIMARY KEY,
    type            text        NOT NULL,
    media_type      text        NOT NULL DEFAULT '',
    status          text        NOT NULL,
    -- recompute_item -> its recompute_batch
    parent_id       uuid,
    account_id      uuid,
    -- pipeline data persisted between states (entity.JobData)
    context         jsonb       NOT NULL DEFAULT '{}',
    result          jsonb       NOT NULL DEFAULT '{}',
    error           text        NOT NULL DEFAULT '',
    -- failed runs of the current status
    attempts        int         NOT NULL DEFAULT 0,
    deadline        timestamptz,
    run_after       timestamptz NOT NULL DEFAULT now(),
    -- true while the job waits for responses or children; wake_seq counts
    -- wake-ups, so a release racing a wake-up is detected
    waiting         boolean     NOT NULL DEFAULT false,
    wake_seq        bigint      NOT NULL DEFAULT 0,
    -- fencing token, +1 on every state write
    version         bigint      NOT NULL DEFAULT 0,
    locked_by       text,
    locked_until    timestamptz,
    -- false from the terminal transition until owned objects are deleted
    cleaned         boolean     NOT NULL DEFAULT false,
    -- Kafka-origin jobs publish their result; reply_sent_at is NULL until then
    reply           boolean     NOT NULL DEFAULT false,
    reply_sent_at   timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX job_runnable_idx ON job (run_after) WHERE status NOT IN ('done', 'duplicate', 'failed') AND NOT waiting;
CREATE INDEX job_deadline_idx ON job (deadline) WHERE status NOT IN ('done', 'duplicate', 'failed');
CREATE INDEX job_uncleaned_idx ON job (updated_at) WHERE status IN ('done', 'duplicate', 'failed') AND NOT cleaned;
CREATE INDEX job_pending_reply_idx ON job (updated_at) WHERE reply AND reply_sent_at IS NULL;
CREATE INDEX job_status_updated_at_idx ON job (status, updated_at);
CREATE INDEX job_parent_idx ON job (parent_id) WHERE parent_id IS NOT NULL;

-- The inputs of a job, one table per job type, one row per job (job_id is
-- both the primary key and the link to job). Written with the job and never
-- changed. Caller inputs (input_s3_path) are never owned or deleted by a job.
CREATE TABLE create_meme_params (
    job_id        uuid PRIMARY KEY REFERENCES job (id) ON DELETE CASCADE,
    input_s3_path text NOT NULL
);

CREATE TABLE update_media_params (
    job_id          uuid PRIMARY KEY REFERENCES job (id) ON DELETE CASCADE,
    -- the meme whose media is replaced
    target_image_id uuid NOT NULL,
    field           text NOT NULL CHECK (field IN ('original', 'thumbnail')),
    input_s3_path   text NOT NULL
);

-- recompute_batch and recompute_item; an item copies the flags of its batch.
CREATE TABLE recompute_params (
    job_id                uuid PRIMARY KEY REFERENCES job (id) ON DELETE CASCADE,
    compute_extractor     boolean NOT NULL,
    compute_embedding     boolean NOT NULL,
    update_storage_items  boolean NOT NULL,
    check_duplicates      boolean NOT NULL,
    include_manual_edited boolean NOT NULL,
    -- batch: the Elasticsearch query of the memes to recompute (NULL: all)
    query                 jsonb,
    -- item: the meme to recompute
    target_image_id       uuid
);

-- Requests a job sent to other services (ffmpeg-service): an outbox row until
-- sent, an inbox row once the response arrives. id is the job id at the other
-- service, derived from (job, status, kind, attempt), so a re-send reuses it.
CREATE TABLE job_request (
    id          uuid PRIMARY KEY,
    job_id      uuid        NOT NULL REFERENCES job (id) ON DELETE CASCADE,
    status      text        NOT NULL,
    kind        text        NOT NULL,
    attempt     int         NOT NULL,
    -- pending -> sent -> received -> applied | ignored
    state       text        NOT NULL,
    payload     jsonb       NOT NULL,
    response    jsonb,
    sends       int         NOT NULL DEFAULT 0,
    sent_at     timestamptz,
    received_at timestamptz,
    deadline    timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX job_request_job_idx ON job_request (job_id);
CREATE INDEX job_request_outstanding_idx ON job_request (deadline) WHERE state IN ('pending', 'sent');

-- Ledger of the S3 objects jobs own. A row is written before its object is
-- uploaded; cleanup deletes the reserved objects of finished jobs.
CREATE TABLE job_object (
    bucket     text        NOT NULL,
    path       text        NOT NULL,
    job_id     uuid        NOT NULL REFERENCES job (id) ON DELETE CASCADE,
    -- reserved -> released | deleted
    state      text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (bucket, path)
);

CREATE INDEX job_object_job_idx ON job_object (job_id);
