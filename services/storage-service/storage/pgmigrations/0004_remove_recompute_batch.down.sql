-- The deleted batches are not restored.
ALTER TABLE recompute_params ADD COLUMN query jsonb;
