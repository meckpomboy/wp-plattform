-- A staging copy is a site with a parent. auth_hash is the bcrypt hash for Basic-Auth.
ALTER TABLE sites ADD COLUMN parent_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN auth_hash TEXT NOT NULL DEFAULT '';
