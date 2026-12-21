-- The job queue (groot: packages/jobs/src/server/schema.ts; groot/jobs).
-- Rows move created → active → completed | failed | cancelled.
CREATE TABLE jobs (
    id TEXT PRIMARY KEY NOT NULL,     -- uuid
    name TEXT NOT NULL,
    data TEXT,                        -- JSON
    state TEXT NOT NULL DEFAULT 'created',
    priority INTEGER NOT NULL DEFAULT 0,
    retry_limit INTEGER NOT NULL DEFAULT 0,
    retry_count INTEGER NOT NULL DEFAULT 0,
    retry_delay INTEGER NOT NULL DEFAULT 0, -- base delay between retries, seconds (doubles per attempt)
    run_at INTEGER NOT NULL,          -- earliest time the job may run
    started_at INTEGER,
    completed_at INTEGER,
    created_at INTEGER NOT NULL,
    output TEXT,                      -- JSON: the handler's result
    error TEXT,                       -- last error message
    singleton_key TEXT
);
CREATE INDEX jobs_state_run_at_idx ON jobs (state, run_at);
CREATE INDEX jobs_state_completed_at_idx ON jobs (state, completed_at);
CREATE INDEX jobs_name_idx ON jobs (name);
CREATE INDEX jobs_created_at_idx ON jobs (created_at);
-- At most one created/active job per name + singleton key, enforced here:
-- two concurrent enqueues cannot both pass a unique index.
CREATE UNIQUE INDEX jobs_singleton_idx ON jobs (name, singleton_key) WHERE state IN ('created', 'active');

-- One recurring schedule per job name.
CREATE TABLE job_schedules (
    name TEXT PRIMARY KEY NOT NULL,
    cron TEXT NOT NULL,
    data TEXT,                        -- JSON
    timezone TEXT,                    -- IANA name; null: the process's local zone
    last_run_at INTEGER,              -- last time the tick enqueued a job for it
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

-- A job's info-and-above log lines, shown on the dashboard.
CREATE TABLE job_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
    job_id TEXT NOT NULL,
    job_name TEXT,
    level TEXT NOT NULL,
    message TEXT NOT NULL,
    data TEXT,                        -- JSON
    timestamp INTEGER NOT NULL
);
CREATE INDEX job_logs_job_id_idx ON job_logs (job_id);
