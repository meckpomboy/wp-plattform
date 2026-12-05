CREATE TABLE sites (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    slug        TEXT    NOT NULL UNIQUE,
    domain      TEXT    NOT NULL UNIQUE,
    www         INTEGER NOT NULL,
    title       TEXT    NOT NULL,
    port        INTEGER NOT NULL UNIQUE,
    status      TEXT    NOT NULL CHECK (status IN ('creating', 'active', 'deleting', 'failed')),
    admin_user  TEXT    NOT NULL,
    admin_email TEXT    NOT NULL,
    db_pass_enc BLOB    NOT NULL,
    mem_limit   INTEGER NOT NULL,
    php_version TEXT    NOT NULL,
    cert_error  TEXT    NOT NULL DEFAULT '',
    job_id      INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL
);
