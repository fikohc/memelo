-- Inputs of action jobs (service/action): the action's name and its params.
CREATE TABLE action_params (
    job_id uuid PRIMARY KEY REFERENCES job (id) ON DELETE CASCADE,
    name   text  NOT NULL,
    params jsonb NOT NULL
);
