BEGIN;
LOCK TABLE item_images IN SHARE ROW EXCLUSIVE MODE;
-- A cast headshot a person chose (manual or locked, an upload included) has
-- no slot below this schema; refuse instead of dropping it. Scan-written
-- headshots are references the next scan of the older binary does not make,
-- so they go. File read failures only defer retries and are dropped; content
-- read from library files stays in item_images.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM item_images WHERE image_type='Profile' AND image_index>0 AND (manual OR locked)) THEN
  RAISE EXCEPTION 'retained cast headshots prevent downgrade' USING ERRCODE='55000';
 END IF;
END $$;
DELETE FROM item_images WHERE image_type='Profile' AND image_index>0;
ALTER TABLE item_images DROP CONSTRAINT item_images_index_type;
ALTER TABLE item_images ADD CONSTRAINT item_images_index_type CHECK(image_index=0 OR image_type IN ('Backdrop','Chapter'));
DROP INDEX item_images_file_content_idx;
DELETE FROM item_image_fetch_failures WHERE remote_url IS NULL;
ALTER TABLE item_image_fetch_failures DROP CONSTRAINT item_image_fetch_failures_pin;
ALTER TABLE item_image_fetch_failures DROP COLUMN source_mtime_unix_nano;
ALTER TABLE item_image_fetch_failures DROP COLUMN source_size;
ALTER TABLE item_image_fetch_failures ALTER COLUMN remote_url SET NOT NULL;
COMMIT;
