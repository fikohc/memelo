-- Jobs that create a meme from a message sent to the bot, shared by all
-- telegram-service pods. A job is a state machine: status is its current
-- state. A pod runs a job under a lease (locked_by/locked_until), renewed by
-- heartbeats; every state write is fenced by version. A job has at most one
-- outstanding request (to youtube-service or storage-service) and waits for
-- its Kafka response without a lease.
CREATE TABLE telegram_job (
    id                  uuid PRIMARY KEY,
    -- telegram_file | youtube
    source              text        NOT NULL,
    media_type          text        NOT NULL,
    status              text        NOT NULL,
    account_id          uuid        NOT NULL,

    -- the message the job was created from
    chat_id             bigint      NOT NULL,
    message_id          int         NOT NULL,
    user_id             bigint      NOT NULL,
    file_id             text        NOT NULL DEFAULT '',
    file_unique_id      text        NOT NULL DEFAULT '',
    mime_type           text        NOT NULL DEFAULT '',
    youtube_url         text        NOT NULL DEFAULT '',
    cache_file_id       boolean     NOT NULL DEFAULT false,

    -- the bot's reply showing the job's state, and its last text
    progress_message_id int         NOT NULL DEFAULT 0,
    progress_text       text        NOT NULL DEFAULT '',
    -- the media in the temp bucket; the job deletes it for telegram_file
    input_s3_path       text        NOT NULL DEFAULT '',
    meme_id             uuid,
    duplicate           boolean     NOT NULL DEFAULT false,

    -- the outstanding request of the current status; request_id is the job
    -- id at the other service
    request_id          uuid UNIQUE,
    request_kind        text        NOT NULL DEFAULT '',
    request_sent_at     timestamptz,
    response            jsonb,

    error               text        NOT NULL DEFAULT '',
    -- failed runs of the current status
    attempts            int         NOT NULL DEFAULT 0,
    run_after           timestamptz NOT NULL DEFAULT now(),
    deadline            timestamptz,
    -- true while the job waits for its response
    waiting             boolean     NOT NULL DEFAULT false,
    -- fencing token, +1 on every state write and lease
    version             bigint      NOT NULL DEFAULT 0,
    locked_by           text,
    locked_until        timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX telegram_job_runnable_idx ON telegram_job (run_after) WHERE status NOT IN ('done', 'failed') AND NOT waiting;
CREATE INDEX telegram_job_deadline_idx ON telegram_job (deadline) WHERE status NOT IN ('done', 'failed');
CREATE INDEX telegram_job_unanswered_idx ON telegram_job (updated_at) WHERE waiting AND response IS NULL;
CREATE INDEX telegram_job_finished_idx ON telegram_job (updated_at) WHERE status IN ('done', 'failed');
