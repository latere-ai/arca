-- The queue of objects whose public mark in the bucket is still to be
-- settled.
--
-- A path's mark lives in two places: files.is_public on its row, and the
-- public-read ACL on the object the row names. A write moves the ACL to the
-- object the path names now. What was written before a write did that is
-- settled from here: pass 11 of spec 010 takes the objects a batch at a
-- time, makes the ACL of each say what the rows say, and removes its row.
-- An empty table means the work is done, and nothing adds to it.
--
-- Every object a file or a version names is queued, because no row says
-- which of them carries the ACL. An open upload is not: its parts are no
-- object yet, and the object it becomes is a write's.
--
-- The column is not called object_id, because that name marks a table that
-- keeps an object's bytes alive (store.ObjectReferenced), and a row here
-- keeps nothing.
--
-- The file is sent as one statement list, so it commits together or not at
-- all. Migrations are forward only (spec 004), and an earlier binary never
-- reads this table.
CREATE TABLE unsettled_marks (
    object   UUID PRIMARY KEY,
    tried_at TIMESTAMPTZ             -- when a run last left it for a later one; NULL is not tried yet
);

INSERT INTO unsettled_marks (object)
SELECT object_id FROM files
UNION
SELECT object_id FROM file_versions;
