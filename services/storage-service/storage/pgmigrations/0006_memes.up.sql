-- Meme metadata, moved here from Elasticsearch. Needs ParadeDB: pg_search
-- for the BM25 text search, pgvector for the embeddings.
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_search;

CREATE TABLE meme (
    image_id                uuid PRIMARY KEY,
    s3_id                   uuid    NOT NULL,
    account_id              uuid    NOT NULL,
    type                    text    NOT NULL,
    hash                    text    NOT NULL DEFAULT '',
    -- the extracted text the BM25 search matches
    result                  text    NOT NULL DEFAULT '',
    result_data             jsonb,
    result_per_video_slices jsonb,
    thumb_size              jsonb,
    image_size              jsonb,
    -- names of the tag vocabulary (lowercase)
    tags                    text[]  NOT NULL DEFAULT '{}',
    edited                  boolean NOT NULL DEFAULT false,
    tags_edited             boolean NOT NULL DEFAULT false,
    -- unix microseconds, as in the meme entity
    created                 bigint  NOT NULL,
    updated                 bigint  NOT NULL,
    -- incremented by every write; SaveIfUnchanged writes only the version it read
    version                 bigint  NOT NULL DEFAULT 1
);

CREATE INDEX meme_account_created_idx ON meme (account_id, created DESC, image_id DESC);
CREATE INDEX meme_account_hash_idx ON meme (account_id, hash);
CREATE INDEX meme_tags_idx ON meme USING gin (tags);
CREATE INDEX meme_search_idx ON meme USING paradedb (image_id, result, tags, account_id, type, created);

-- One row per embedding of a meme: one for an image, one per slice of a video.
CREATE TABLE meme_embedding (
    image_id   uuid    NOT NULL REFERENCES meme (image_id) ON DELETE CASCADE,
    ord        integer NOT NULL,
    -- the meme's account, so the kNN search filters without a join
    account_id uuid    NOT NULL,
    model      text    NOT NULL,
    type       text    NOT NULL,
    time_start integer NOT NULL,
    time_end   integer NOT NULL,
    -- the dimension must equal extracting.embedding-dimensions (checked at startup)
    embedding  vector(1408) NOT NULL,
    PRIMARY KEY (image_id, ord)
);

CREATE INDEX meme_embedding_vector_idx ON meme_embedding USING hnsw (embedding vector_cosine_ops);
