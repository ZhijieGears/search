package ops

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ZhijieGears/search/gen"
)

type Store struct {
	pool    *pgxpool.Pool
	lexical Lexical
	// ExactUpTo is how many documents a filter may let through for a vector search to compare with each of them;
	// the tests walk the graph with fewer.
	ExactUpTo int
}

func NewStore(pool *pgxpool.Pool, lexical Lexical) *Store { return &Store{pool, lexical, exactUpTo} }

// generation is one build of an index (migrations/00001_indexes.sql).
type generation struct {
	id       int64
	state    string
	settings gen.Settings
	analysis int
	copiedTo int64
}

const (
	serving  = "serving"
	building = "building"
	retired  = "retired"
)

func (g *generation) analyzer(l Lexical) *analyzer {
	names := make([]string, len(g.settings.Languages))
	for i, n := range g.settings.Languages {
		names[i] = string(n)
	}
	return newAnalyzer(names, l)
}

// sqlState of PostgreSQL 18, appendix A.
const (
	serializationFailure = "40001"
	deadlockDetected     = "40P01"
	undefinedTable       = "42P01"
)

func state(err error) string {
	if e, ok := errors.AsType[*pgconn.PgError](err); ok {
		return e.Code
	}
	return ""
}

const attempts = 5

// again runs an operation that is one transaction until it met none of the states another transaction can put it in:
// the tables of a generation went between looking it up and reading it, or two writers waited for each other.
func again(ctx context.Context, f func() error) error {
	for try := 1; ; try++ {
		err := f()
		switch state(err) {
		case serializationFailure, deadlockDetected, undefinedTable:
			if try < attempts && ctx.Err() == nil {
				continue
			}
		}
		return err
	}
}

// Every statement is planned with its arguments, which differ too much from request to request for one plan. The
// JIT of PostgreSQL 18 takes longer to compile these queries than to run them.
const readSettings = `SET LOCAL plan_cache_mode = force_custom_plan; SET LOCAL jit = off; SET LOCAL work_mem = '32MB'`

// Writes look rows up by their keys, however little the statistics of a new table say.
const writeSettings = `SET LOCAL plan_cache_mode = force_custom_plan; SET LOCAL jit = off; SET LOCAL enable_seqscan = off; SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off`

// read runs f on one snapshot of the generation that serves.
func (s *Store) read(ctx context.Context, index gen.Name, f func(tx pgx.Tx, g *generation) error) error {
	return again(ctx, func() error {
		return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, readSettings); err != nil {
				return err
			}
			gs, err := generations(ctx, tx, index)
			if err != nil {
				return err
			}
			return f(tx, gs[0])
		})
	})
}

type lock string

// Writers of documents share the index; who changes its generations has it alone.
const (
	lockShared    lock = " FOR SHARE OF i"
	lockExclusive lock = " FOR UPDATE OF i"
)

func (s *Store) write(ctx context.Context, index gen.Name, l lock, f func(tx pgx.Tx, gs []*generation) error) error {
	return again(ctx, func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, writeSettings); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SELECT FROM search_index i WHERE name = $1"+string(l), string(index)); err != nil {
				return err
			}
			gs, err := generations(ctx, tx, index)
			if err != nil {
				return err
			}
			return f(tx, gs)
		})
	})
}

// generations gives the one that serves and, if there is one, the one being built.
func generations(ctx context.Context, tx pgx.Tx, index gen.Name) ([]*generation, error) {
	rows, err := tx.Query(ctx, `SELECT g.id, g.state, g.settings, g.analysis, g.copied_to FROM search_index i JOIN generation g ON g.index_id = i.id
		WHERE i.name = $1 AND g.state <> 'retired' ORDER BY g.state DESC`, string(index))
	if err != nil {
		return nil, err
	}
	gs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*generation, error) {
		g := &generation{}
		var settings []byte
		if err := r.Scan(&g.id, &g.state, &settings, &g.analysis, &g.copiedTo); err != nil {
			return nil, err
		}
		return g, g.settings.UnmarshalJSON(settings)
	})
	if err != nil {
		return nil, err
	}
	if len(gs) == 0 {
		return nil, notFound(string(index))
	}
	return gs, nil
}

func newGeneration(ctx context.Context, tx pgx.Tx, index gen.Name, state string, s *gen.Settings) error {
	b, err := s.MarshalJSON()
	if err != nil {
		return err
	}
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO generation (index_id, state, settings, analysis) SELECT id, $2, $3, $4 FROM search_index WHERE name = $1 RETURNING id`,
		string(index), state, b, AnalysisVersion).Scan(&id)
	if err != nil {
		return err
	}
	v, isHalf := s.Vector.Value, false
	if s.Vector.Set {
		isHalf = half(v)
	}
	_, err = tx.Exec(ctx, "SELECT make_generation($1, $2, $3, $4)", id, v.Dimensions, isHalf, string(v.Distance))
	return err
}

func (s *Store) CreateIndex(ctx context.Context, req *gen.CreateIndexRequest) (*gen.Index, error) {
	settings := req.Settings
	if err := checkSettings(&settings); err != nil {
		return nil, err
	}
	err := again(ctx, func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			made, err := tx.Exec(ctx, "INSERT INTO search_index (name) VALUES ($1) ON CONFLICT DO NOTHING", string(req.Index))
			if err != nil {
				return err
			}
			if made.RowsAffected() == 1 {
				return newGeneration(ctx, tx, req.Index, serving, &settings)
			}
			gs, err := generations(ctx, tx, req.Index)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(gs[0].settings, settings) {
				return conflict(CodeIndexExists, "the index %s exists with other settings; startRebuild changes them", req.Index)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return s.index(ctx, req.Index)
}

func (s *Store) index(ctx context.Context, name gen.Name) (*gen.Index, error) {
	list, err := s.ListIndexes(ctx, &gen.ListIndexesRequest{Indexes: []gen.Name{name}})
	if err != nil {
		return nil, err
	}
	if len(list.Indexes) == 0 {
		return nil, notFound(string(name))
	}
	return &list.Indexes[0], nil
}

func (s *Store) ListIndexes(ctx context.Context, req *gen.ListIndexesRequest) (*gen.IndexList, error) {
	out := &gen.IndexList{}
	err := again(ctx, func() error {
		out.Indexes = []gen.Index{}
		return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "SELECT name FROM search_index WHERE $1::text[] IS NULL OR name = ANY($1) ORDER BY name", texts(req.Indexes))
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, n := range names {
				i, err := describe(ctx, tx, gen.Name(n))
				if err != nil {
					return err
				}
				out.Indexes = append(out.Indexes, *i)
			}
			return nil
		})
	})
	return out, err
}

func texts[T ~string](list []T) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}

func describe(ctx context.Context, tx pgx.Tx, name gen.Name) (*gen.Index, error) {
	gs, err := generations(ctx, tx, name)
	if err != nil {
		return nil, err
	}
	count := func(g *generation) (all, vectors int64, err error) {
		err = tx.QueryRow(ctx, fmt.Sprintf("SELECT count(*), count(*) FILTER (WHERE has_vector) FROM doc_%d", g.id)).Scan(&all, &vectors)
		return all, vectors, err
	}
	out := &gen.Index{Index: name, Settings: gs[0].settings, Outdated: gs[0].analysis < AnalysisVersion}
	if out.Documents, out.DocumentsWithVector, err = count(gs[0]); err != nil || len(gs) < 2 {
		return out, err
	}
	r := gen.Rebuild{Settings: gs[1].settings}
	if r.Documents, r.DocumentsWithVector, err = count(gs[1]); err != nil {
		return nil, err
	}
	if r.Remaining, err = remaining(ctx, tx, gs); err != nil {
		return nil, err
	}
	out.Rebuild.SetTo(r)
	return out, nil
}

func (s *Store) DropIndex(ctx context.Context, req *gen.IndexRequest) (*gen.Dropped, error) {
	out := &gen.Dropped{}
	err := again(ctx, func() error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			out.Dropped = false
			var id int64
			err := tx.QueryRow(ctx, "SELECT id FROM search_index WHERE name = $1 FOR UPDATE", string(req.Index)).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SELECT drop_generation(id) FROM generation WHERE index_id = $1 ORDER BY id", id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "DELETE FROM search_index WHERE id = $1", id); err != nil {
				return err
			}
			out.Dropped = true
			return nil
		})
	})
	return out, err
}
