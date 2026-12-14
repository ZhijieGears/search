package exact

import (
	"github.com/ZhijieGears/search/bench/adapt/plain"
)

const script = `CREATE VIEW every_%[1]d AS SELECT * FROM vector_%[1]d`

var Prepare, Run = plain.Candidate("bench_exact", "every", script, false)
