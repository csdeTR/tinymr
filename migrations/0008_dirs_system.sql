ALTER TABLE dirs ADD COLUMN system INTEGER NOT NULL DEFAULT 0;

UPDATE dirs SET system = 1 WHERE id = (
  SELECT id FROM dirs WHERE parent_id IS NULL
  ORDER BY CASE WHEN name = 'default' THEN 0 ELSE 1 END, id
  LIMIT 1
);
