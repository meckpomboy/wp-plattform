CREATE TABLE packages (
    id     INTEGER PRIMARY KEY AUTOINCREMENT,
    kind   TEXT NOT NULL CHECK (kind IN ('plugin', 'theme')),
    source TEXT NOT NULL CHECK (source IN ('wporg', 'zip')),
    slug   TEXT NOT NULL,
    name   TEXT NOT NULL,
    UNIQUE (kind, slug)
);

CREATE TABLE package_versions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    package_id  INTEGER NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    version     TEXT    NOT NULL,
    path        TEXT    NOT NULL,
    sha256      TEXT    NOT NULL,
    uploaded_at INTEGER NOT NULL,
    UNIQUE (package_id, version)
);

CREATE TABLE templates (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    name           TEXT    NOT NULL UNIQUE,
    locale         TEXT    NOT NULL,
    timezone       TEXT    NOT NULL,
    permalink      TEXT    NOT NULL,
    remove_samples INTEGER NOT NULL,
    woocommerce    INTEGER NOT NULL,
    no_file_edit   INTEGER NOT NULL,
    system_cron    INTEGER NOT NULL,
    extra_wpcli    TEXT    NOT NULL DEFAULT ''
);

CREATE TABLE template_packages (
    template_id INTEGER NOT NULL REFERENCES templates(id) ON DELETE CASCADE,
    package_id  INTEGER NOT NULL REFERENCES packages(id),
    activate    INTEGER NOT NULL,
    position    INTEGER NOT NULL,
    PRIMARY KEY (template_id, package_id)
);

ALTER TABLE sites ADD COLUMN template_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN system_cron INTEGER NOT NULL DEFAULT 0;

INSERT INTO packages (id, kind, source, slug, name) VALUES (1, 'plugin', 'wporg', 'wp-mail-smtp', 'wp-mail-smtp');
INSERT INTO templates (id, name, locale, timezone, permalink, remove_samples, woocommerce, no_file_edit, system_cron) VALUES
    (1, 'Firmenseite', 'de_DE', 'Europe/Berlin', '/%postname%/', 1, 0, 1, 1),
    (2, 'WooCommerce', 'de_DE', 'Europe/Berlin', '/%postname%/', 1, 1, 1, 1),
    (3, 'Blog',        'de_DE', 'Europe/Berlin', '/%year%/%monthnum%/%postname%/', 1, 0, 1, 1),
    (4, 'Leer',        'de_DE', 'Europe/Berlin', '/%postname%/', 0, 0, 1, 1);
INSERT INTO template_packages (template_id, package_id, activate, position) VALUES (1, 1, 1, 1), (2, 1, 1, 1), (3, 1, 1, 1);
