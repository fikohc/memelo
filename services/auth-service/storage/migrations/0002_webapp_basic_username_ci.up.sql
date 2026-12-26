-- Usernames are unique ignoring case: signup stores them lowercase and login
-- looks them up by lower(username).
CREATE UNIQUE INDEX integration_webapp_basic_username_lower_idx ON integration_webapp_basic (lower(username));
