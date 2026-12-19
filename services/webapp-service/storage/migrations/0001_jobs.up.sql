-- Jobs that create a meme, or replace a meme's media, from an upload of the
-- browser, shared by all webapp-service pods. A job is a state machine:
-- status is its current state. A pod runs a job under a lease
-- (locked_by/locked_until), renewed by heartbeats; every state write is
-- fenced by version. A job has at most one outstanding request (to
-- storage-service) and waits for its Kafka response without a lease.
CREATE TABLE webapp_job (
    id              uuid PRIMARY KEY,
    -- create_meme | update_media
    type            text        NOT NULL,
    -- image | video
    media_type      text        NOT NULL,
    status          text        NOT NULL,
    account_id      uuid        NOT NULL,

    -- the browser's upload in the temp bucket; owned by the job (job_object)
    input_s3_path   text        NOT NULL,
    mime_type       text        NOT NULL DEFAULT '',
    -- update_media: original | thumbnail
    field           text        NOT NULL DEFAULT '',
    -- update_media: the meme changed; create_meme: the meme created or duplicated
    meme_id         uuid,
    duplicate       boolean     NOT NULL DEFAULT false,
    -- cleaned: finished, and all its objects are deleted; only cleaned jobs
    -- are purged
    cleaned         boolean     NOT NULL DEFAULT false,

    -- the outstanding request of the current status; request_id is the job
    -- id at storage-service
    request_id      uuid UNIQUE,
    request_kind    text        NOT NULL DEFAULT '',
    request_sent_at timestamptz,
    response        jsonb,

    error           text        NOT NULL DEFAULT '',
    -- failed runs of the current status
    attempts        int         NOT NULL DEFAULT 0,
    run_after       timestamptz NOT NULL DEFAULT now(),
    deadline        timestamptz,
    -- true while the job waits for its response
    waiting         boolean     NOT NULL DEFAULT false,
    -- fencing token, +1 on every state write and lease
    version         bigint      NOT NULL DEFAULT 0,
    locked_by       text,
    locked_until    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX webapp_job_runnable_idx ON webapp_job (run_after) WHERE status NOT IN ('done', 'failed') AND NOT waiting;
CREATE INDEX webapp_job_deadline_idx ON webapp_job (deadline) WHERE status NOT IN ('done', 'failed');
CREATE INDEX webapp_job_unanswered_idx ON webapp_job (updated_at) WHERE waiting AND response IS NULL;
CREATE INDEX webapp_job_uncleaned_idx ON webapp_job (updated_at) WHERE status IN ('done', 'failed') AND NOT cleaned;

-- The temp-bucket objects a job owns (the browser's upload), reserved before
-- the job uses them. All are internal (export = false): storage-service has
-- read the upload before the job finishes, so they are deleted once it is.
-- reserved -> deleted
CREATE TABLE job_object (
    path       text        PRIMARY KEY,
    job_id     uuid        NOT NULL REFERENCES webapp_job (id) ON DELETE CASCADE,
    state      text        NOT NULL,
    export     boolean     NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX job_object_job_idx ON job_object (job_id);
