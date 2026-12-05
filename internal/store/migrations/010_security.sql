-- One row per vulnerability and installed version; sites come from the inventory.
CREATE TABLE vulns (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL,
    slug       TEXT NOT NULL,
    version    TEXT NOT NULL,
    fixed_in   TEXT NOT NULL,
    title      TEXT NOT NULL,
    rating     TEXT NOT NULL,
    score      REAL NOT NULL,
    url        TEXT NOT NULL,
    notice     TEXT NOT NULL,
    checked_at INTEGER NOT NULL
);

CREATE TABLE hardening (
    site_id      INTEGER PRIMARY KEY REFERENCES sites(id) ON DELETE CASCADE,
    no_file_edit INTEGER NOT NULL,
    no_web_cron  INTEGER NOT NULL,
    checked_at   INTEGER NOT NULL
);
