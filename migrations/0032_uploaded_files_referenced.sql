-- Files uploaded through POST /api/groups/{id}/files were recorded in
-- uploaded_files but nothing ever reclaimed the ones no post was built from:
-- a user who picked a photo and then changed their mind left it on disk for
-- good. The daily quota bounded how fast that could happen, nothing bounded
-- the total, and the host has 30 GB.
--
-- referenced_at records when a post was created that uses the file, so the
-- retention job can tell an abandoned upload from one in use and leave
-- referenced files alone for as long as the post exists.
ALTER TABLE uploaded_files
    ADD COLUMN IF NOT EXISTS referenced_at TIMESTAMPTZ;

-- Every file recorded before this migration is treated as referenced, so the
-- job can only ever reclaim uploads made after it. Rows written between
-- migration 0030 and this one belong to posts that were created without
-- marking anything, and deleting those would take media out of live posts.
UPDATE uploaded_files SET referenced_at = created_at WHERE referenced_at IS NULL;

-- The job scans only unreferenced rows, oldest first.
CREATE INDEX IF NOT EXISTS idx_uploaded_files_unreferenced
    ON uploaded_files (created_at)
    WHERE referenced_at IS NULL;
