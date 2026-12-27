-- Embeddings of search query texts, the second level of the query embedding
-- cache (the first is in memory). A row is keyed by the text's id
-- (uuidv5 of the text), the model and the dimension, so a change of either
-- never returns a stale vector.
CREATE TABLE text_embedding (
    text_id      uuid        NOT NULL,
    model        text        NOT NULL,
    dimensions   integer     NOT NULL,
    text         text        NOT NULL,
    -- unconstrained: the vector is only read back by key, never searched
    embedding    vector      NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- every use of the row: Postgres hits, plus in-memory hits flushed in batches
    usage_count  bigint      NOT NULL DEFAULT 1,
    last_used_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (text_id, model, dimensions)
);

-- eviction order: the least used first, then the oldest
CREATE INDEX text_embedding_eviction_idx ON text_embedding (usage_count, last_used_at);
