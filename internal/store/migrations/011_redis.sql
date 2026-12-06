-- 1 while the site has its own Redis container for the object cache.
ALTER TABLE sites ADD COLUMN redis INTEGER NOT NULL DEFAULT 0;
