-- A step that changes a machine's network reverts on its own when Lanvoy
-- cannot reach the machine on its new settings in time, and every preview
-- marks it, as design/concepts/changes.md describes.
ALTER TABLE history.change_steps ADD COLUMN reverts boolean NOT NULL DEFAULT false;
