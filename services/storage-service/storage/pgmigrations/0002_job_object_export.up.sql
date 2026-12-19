-- export: an object handed to another service, which reads it after the job
-- finished; it is deleted at the job's end + TTL. All of storage-service's
-- objects are internal (deleted once the job is finished; media objects are
-- released to the meme), so every row is false. The column keeps job_object
-- the same in every service with jobs.
ALTER TABLE job_object ADD COLUMN export boolean NOT NULL DEFAULT false;
