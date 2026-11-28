BEGIN;
-- Number 116: 115 is reserved for another branch; the numbers are ordered
-- when the branches merge (ADR 0006).
--
-- G40.7: image_refresh also reads the library file of local and NFO rows
-- that have no content yet, in place, and fills their content columns. A
-- failed read is remembered like a failed fetch, pinned to the file version
-- (size and modification time the scan recorded) instead of a URL, so a
-- changed file is a candidate again at once. Exactly one pin is set.
ALTER TABLE item_image_fetch_failures ALTER COLUMN remote_url DROP NOT NULL;
ALTER TABLE item_image_fetch_failures ADD COLUMN source_size bigint CONSTRAINT item_image_fetch_failures_source_size_check CHECK(source_size>=0);
ALTER TABLE item_image_fetch_failures ADD COLUMN source_mtime_unix_nano bigint;
ALTER TABLE item_image_fetch_failures ADD CONSTRAINT item_image_fetch_failures_pin CHECK(
 (remote_url IS NULL)<>(source_size IS NULL) AND (source_size IS NULL)=(source_mtime_unix_nano IS NULL));

-- Library file rows of a library still waiting for content, in ID order;
-- only those rows carry an entry.
CREATE INDEX item_images_file_content_idx ON item_images(library_id,id)
 WHERE root_id IS NOT NULL AND source_kind IN ('local','nfo') AND content_sha256 IS NULL;

-- G40.1: Profile becomes a gallery. Its index is the position of the actor
-- in the item's actors fact, so every cast member of an item has a slot for
-- its headshot (.actors/<name>.<ext>, or the NFO <actor><thumb>).
ALTER TABLE item_images DROP CONSTRAINT item_images_index_type;
ALTER TABLE item_images ADD CONSTRAINT item_images_index_type CHECK(image_index=0 OR image_type IN ('Backdrop','Chapter','Profile'));
COMMIT;
