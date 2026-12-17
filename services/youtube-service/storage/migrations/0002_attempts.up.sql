-- How many times a job was started. A run interrupted by a graceful shutdown
-- does not count, so only crashes and lost leases use up attempts.
ALTER TABLE download_job ADD COLUMN attempts int NOT NULL DEFAULT 0;
