// Package store gives the candidates one database with the fixtures of the cases and the large indexes of
// bench/cases, so that each of their programs need not load them again. It stays for the next one; gearkit v0.7.0
// (dbtest) removes it a day after its making, when its server next makes a template.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/gen"
	"github.com/ZhijieGears/search/internal/casejson"
	"github.com/ZhijieGears/search/internal/lexdata"
)

// Store is the Gear on that database, and the database as its owner sees it, where the other candidates keep theirs.
type Store struct {
	Gear  *search.Gear
	Owner *pgxpool.Pool
}

// Open makes the database unless another program of the run has.
var Open = sync.OnceValue(func() *Store {
	s, err := open(context.Background())
	if err != nil {
		panic(err)
	}
	return s
})

var fixtures = []string{"library", "points-cosine", "points-inner_product", "points-l2"}

func open(ctx context.Context) (s *Store, err error) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..", "..")
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	key, err := content(root)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cache, "gears", "bench")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	note := filepath.Join(dir, "search-"+os.Getenv("GEAR_TEST_POSTGRES")+"-"+key+".json")
	lock, err := os.OpenFile(note+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(note); err == nil {
		var db dbtest.DB
		if json.Unmarshal(b, &db) == nil {
			if s, err := connect(ctx, db); err == nil {
				return s, nil
			}
		}
	}
	db, drop, err := dbtest.Create(ctx, "search", search.Migrations)
	if err != nil {
		return nil, err
	}
	if s, err = connect(ctx, db); err == nil {
		err = s.load(ctx, root)
	}
	if err != nil {
		_ = drop()
		return nil, err
	}
	b, err := json.Marshal(db)
	if err != nil {
		return nil, err
	}
	return s, os.WriteFile(note, b, 0o600)
}

func connect(ctx context.Context, db dbtest.DB) (*Store, error) {
	c, err := lexdata.Config(gearkit.LoadModes()["lazy"])
	if err != nil {
		return nil, err
	}
	c.Database = db.URL
	g, _, err := search.New("", c)
	if err != nil {
		return nil, err
	}
	owner, err := pgxpool.New(ctx, db.OwnerURL)
	if err != nil {
		return nil, err
	}
	return &Store{g, owner}, owner.Ping(ctx)
}

// content is what the database is made from.
func content(root string) (string, error) {
	h := sha256.New()
	files, err := filepath.Glob(filepath.Join(root, "migrations", "*.sql"))
	if err != nil {
		return "", err
	}
	for _, d := range []string{"ops", "bench/adapt/*", "bench/cases"} {
		more, err := filepath.Glob(filepath.Join(root, d, "*.go"))
		if err != nil {
			return "", err
		}
		files = append(files, more...)
	}
	for _, f := range fixtures {
		files = append(files, filepath.Join(root, "tests", "fixtures", f+".json"))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s %d\n%s", filepath.Base(f), len(b), b)
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

func (s *Store) load(ctx context.Context, root string) error {
	setup := casejson.Setup{Dir: filepath.Join(root, "tests", "fixtures"), Post: func(op string, request any) error {
		b, err := json.Marshal(request)
		if err != nil {
			return err
		}
		switch op {
		case "createIndex":
			var r gen.CreateIndexRequest
			if err := r.UnmarshalJSON(b); err != nil {
				return err
			}
			_, err = s.Gear.CreateIndex(ctx, &r)
		case "putDocuments":
			var r gen.PutDocumentsRequest
			if err := r.UnmarshalJSON(b); err != nil {
				return err
			}
			_, err = s.Gear.PutDocuments(ctx, &r)
		}
		return err
	}}
	for _, f := range fixtures {
		if err := setup.Prepare(map[string]any{"fixture": f}); err != nil {
			return err
		}
	}
	settings := gen.Settings{
		Languages: []gen.Language{"en"}, TextFields: []gen.Name{"body"},
		FilterFields: []gen.FilterField{{Name: "group", Type: gen.FilterFieldTypeKeyword, Facet: gen.NewOptBool(true)}},
	}
	if err := s.fill(ctx, cases.Words, settings, cases.WordDocuments()); err != nil {
		return err
	}
	settings.Vector.SetTo(gen.VectorSettings{Model: cases.VectorModel, Dimensions: cases.Dimensions, Distance: gen.VectorSettingsDistanceCosine})
	if err := s.fill(ctx, cases.Vectors, settings, cases.VectorDocuments()); err != nil {
		return err
	}
	_, err := s.Owner.Exec(ctx, "VACUUM ANALYZE")
	return err
}

func (s *Store) fill(ctx context.Context, index gen.Name, settings gen.Settings, docs []cases.Document) error {
	if _, err := s.Gear.CreateIndex(ctx, &gen.CreateIndexRequest{Index: index, Settings: settings}); err != nil {
		return err
	}
	for some := range slices.Chunk(docs, 1000) {
		req := &gen.PutDocumentsRequest{Index: index}
		for _, d := range some {
			g := gen.Document{Key: gen.Key(d.Key), Attributes: []gen.Attribute{{Field: "group", Values: append([]string{}, d.Groups...)}}}
			if d.Words != nil {
				g.Texts = []gen.FieldText{{Field: "body", Text: strings.Join(d.Words, " ")}}
			}
			if d.Vector != nil {
				g.Vector.SetTo(gen.Vector{Model: cases.VectorModel, Values: d.Vector})
			}
			req.Documents = append(req.Documents, g)
		}
		if _, err := s.Gear.PutDocuments(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

// Tables gives the tables of the index a candidate reads, made once by the candidate's script; %[1]d in it is the
// number the Gear's tables of the index end with.
func (s *Store) Tables(ctx context.Context, index, schema, script string) (int64, error) {
	var id int64
	err := s.Owner.QueryRow(ctx, "SELECT g.id FROM gear_search.search_index i JOIN gear_search.generation g ON g.index_id = i.id WHERE i.name = $1", index).Scan(&id)
	if err != nil {
		return 0, err
	}
	c, err := s.Owner.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Release()
	if _, err := c.Exec(ctx, "SELECT pg_advisory_lock(hashtext('bench tables'))"); err != nil {
		return 0, err
	}
	defer func() { _, _ = c.Exec(ctx, "SELECT pg_advisory_unlock(hashtext('bench tables'))") }()
	var there bool
	if err := c.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", fmt.Sprintf("%s.done_%d", schema, id)).Scan(&there); err != nil || there {
		return id, err
	}
	_, err = c.Exec(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %[2]s; SET search_path = %[2]s, gear_search, public; "+script+"; CREATE TABLE done_%[1]d (); RESET search_path", id, schema))
	return id, err
}
