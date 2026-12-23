-- Recompute batches are removed: a recompute is one recompute_item per
-- meme. Items of old batches become root jobs; the batches (which own no
-- objects) go, with their params and requests.
UPDATE job SET parent_id = NULL WHERE parent_id IN (SELECT id FROM job WHERE type = 'recompute_batch');

DELETE FROM job WHERE type = 'recompute_batch';

ALTER TABLE recompute_params DROP COLUMN query;
