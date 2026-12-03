-- Postgres init. Runs once, on an empty data directory, by the postgres image's own entrypoint.
--
-- The `temporal` database is created by POSTGRES_DB; the visibility store needs its own, and Temporal's
-- config template defaults it to `temporal_visibility`. Creating it here rather than in the schema Job keeps
-- the Job to schema work only, and keeps "the database exists" independent of a tool's plugin support.
CREATE DATABASE temporal_visibility;
