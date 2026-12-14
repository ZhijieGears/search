// Package ivfflat searches vectors in the lists of pgvector 1.0.0's IVFFlat index instead of its HNSW graph.
package ivfflat

import (
	"github.com/ZhijieGears/search/bench/adapt/plain"
)

// One list for a thousand vectors, as the README of pgvector 1.0.0 advises (section IVFFlat).
const script = `CREATE TABLE listed_%[1]d AS SELECT * FROM vector_%[1]d;
ALTER TABLE listed_%[1]d ADD PRIMARY KEY (doc);
DO $$ DECLARE o text; BEGIN
  SELECT CASE s.settings->'vector'->>'distance' WHEN 'cosine' THEN 'cosine' WHEN 'l2' THEN 'l2' ELSE 'ip' END INTO o FROM generation s WHERE id = %[1]d;
  EXECUTE format('CREATE INDEX ON listed_%[1]d USING ivfflat (embedding %%s_%%s_ops) WITH (lists = %%s)',
    (SELECT format_type(atttypid, NULL) FROM pg_attribute WHERE attrelid = 'listed_%[1]d'::regclass AND attname = 'embedding'), o, (SELECT greatest(1, count(*) / 1000) FROM listed_%[1]d));
END $$;
ANALYZE listed_%[1]d`

var Prepare, Run = plain.Candidate("bench_ivfflat", "listed", script, true)
