ALTER TABLE episodes
ADD COLUMN category TEXT NOT NULL DEFAULT 'change'
CHECK(category IN ('incident', 'decision', 'change', 'routine'));
