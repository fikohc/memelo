-- The user who submitted the job; NULL for jobs from before logins.
ALTER TABLE webapp_job ADD COLUMN user_id uuid;
