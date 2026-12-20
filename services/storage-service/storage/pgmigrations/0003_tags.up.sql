-- The global tag vocabulary. New images are tagged with the tags the decision
-- model finds above the threshold; the meme document keeps the tag names.
CREATE TABLE tag (
    id          uuid PRIMARY KEY,
    -- lowercase; unique ignoring case
    name        text        NOT NULL,
    -- tells the decision model what the tag means
    description text        NOT NULL DEFAULT '',
    -- overrides the global tagging threshold for this tag
    threshold   double precision,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX tag_name_idx ON tag (lower(name));

-- recompute re-tags memes when set
ALTER TABLE recompute_params ADD COLUMN compute_tags boolean NOT NULL DEFAULT false;
