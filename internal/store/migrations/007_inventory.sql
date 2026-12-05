-- What was installed at the last check; new_version is empty if up to date.
CREATE TABLE inventory (
    site_id     INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL,
    slug        TEXT    NOT NULL,
    version     TEXT    NOT NULL,
    new_version TEXT    NOT NULL,
    checked_at  INTEGER NOT NULL,
    PRIMARY KEY (site_id, kind, slug)
);
