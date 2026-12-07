-- Providers, models, routes and gateway settings (ADR-0021). Each row is one
-- entry; body is its JSON (config.ProviderFile, ModelFile, RouteFile or
-- Settings). The whole set is small and is rewritten in one transaction on
-- every change, so position keeps the order the operator sees.
CREATE TABLE config (
  kind     TEXT NOT NULL,               -- provider | model | route | settings
  name     TEXT NOT NULL,
  position INTEGER NOT NULL,
  body     TEXT NOT NULL,
  PRIMARY KEY (kind, name)
);

-- One row. version goes up by one on every change: the gateway polls it to
-- notice changes made by the CLI, and a save must name the version it was
-- based on (optimistic concurrency). Version 0 means "never configured".
CREATE TABLE config_meta (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  version       INTEGER NOT NULL,
  updated_at    TEXT,
  imported_from TEXT                    -- the YAML file it was first imported from, if any
);
INSERT INTO config_meta (id, version) VALUES (1, 0);
