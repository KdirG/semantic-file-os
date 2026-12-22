-- Per-folder opt-in for automatic renaming (default OFF)
-- Also resets global auto_rename_enabled to 'false' once on existing installations.

ALTER TABLE watched_roots ADD COLUMN auto_rename INTEGER NOT NULL DEFAULT 0;

UPDATE settings
SET value = 'false', updated_at = unixepoch()
WHERE key = 'auto_rename_enabled';
