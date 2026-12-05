-- Backup to offer when the site did not answer after an update.
ALTER TABLE sites ADD COLUMN update_backup INTEGER NOT NULL DEFAULT 0;
