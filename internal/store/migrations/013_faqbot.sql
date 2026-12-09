-- 1 while the FAQ bot plugin is installed in wp-content/mu-plugins of the site.
ALTER TABLE sites ADD COLUMN faqbot INTEGER NOT NULL DEFAULT 0;
