-- No foreign key: the rows of a deleted site tell when its snapshots may go.
CREATE TABLE backups (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    site_id     INTEGER NOT NULL,
    snapshot_id TEXT    NOT NULL,
    kind        TEXT    NOT NULL,
    size        INTEGER NOT NULL,
    created_at  INTEGER NOT NULL
);
CREATE INDEX backups_site ON backups(site_id, created_at);

CREATE TABLE deleted_sites (
    slug       TEXT    NOT NULL,
    deleted_at INTEGER NOT NULL
);

ALTER TABLE sites ADD COLUMN backup_error TEXT NOT NULL DEFAULT '';
