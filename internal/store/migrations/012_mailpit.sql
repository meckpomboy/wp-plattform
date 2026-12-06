-- 1 while the shared Mailpit container is connected to the network of the site.
ALTER TABLE sites ADD COLUMN mailpit INTEGER NOT NULL DEFAULT 0;
