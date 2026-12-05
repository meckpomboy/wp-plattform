-- Last seen certificate per name. Uploaded certificates live as files in certs/.
CREATE TABLE certs (
    domain     TEXT PRIMARY KEY,
    issuer     TEXT    NOT NULL,
    not_before INTEGER NOT NULL,
    not_after  INTEGER NOT NULL,
    last_error TEXT    NOT NULL,
    updated_at INTEGER NOT NULL
);
