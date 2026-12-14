package search

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database"
	"github.com/ZhijieGears/lexical"
	lexicalgen "github.com/ZhijieGears/lexical/gen"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ZhijieGears/search/gen"
	"github.com/ZhijieGears/search/ops"
)

//go:embed gear.yaml
var Manifest []byte

//go:embed migrations/*.sql
var Migrations embed.FS

type Gear struct {
	pool  *pgxpool.Pool
	store *ops.Store
}

var _ gen.Handler = (*Gear)(nil)

const name = "search"

// New builds the Gear on its part of the project's database, c.Database. Its one load unit (launchpad
// gears/README.md section 2.5) is the Gear of gear.yaml needs, opened on its own directory and config, which c.Need
// gives.
func New(dataDir string, c gearkit.Config) (*Gear, *gearkit.Units, error) {
	units := gearkit.NewUnits(c)
	if _, err := units.Data(dataDir, Manifest); err != nil {
		return nil, nil, err
	}
	dir, config, err := c.Need("lexical")
	if err != nil {
		return nil, nil, err
	}
	words := words{gearkit.Unit(units, "lexical", func() (*lexical.Gear, error) {
		g, _, err := lexical.New(dir, config)
		return g, err
	})}
	if err := units.Start(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, c.Database, name)
	if err != nil {
		return nil, nil, err
	}
	if err := checkVector(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, err
	}
	return &Gear{pool, ops.NewStore(pool, words)}, units, nil
}

// pgvector 0.8.7 is the first without CVE-2026-103484 (https://api.osv.dev/v1/vulns/CVE-2026-103484), CVE-2026-18022 and
// CVE-2026-3172; 0.8.3 and 0.8.4 repaired HNSW indexes that VACUUM could damage.
var safeVector = [3]int{0, 8, 7}

func checkVector(ctx context.Context, pool *pgxpool.Pool) error {
	var version string
	err := pool.QueryRow(ctx, "SELECT coalesce((SELECT extversion FROM pg_extension WHERE extname = 'vector'), '')").Scan(&version)
	if err != nil {
		return err
	}
	if !atLeast(version, safeVector) {
		return fmt.Errorf("the database has pgvector %q, search needs 0.8.7 or newer (older ones have known security holes): install it on the server and run ALTER EXTENSION vector UPDATE", version)
	}
	return nil
}

func atLeast(version string, least [3]int) bool {
	var have [3]int
	parts := strings.SplitN(version, ".", 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		have[i] = n
	}
	return slices.Compare(have[:], least[:]) >= 0
}

func (g *Gear) Close() { g.pool.Close() }

func Open(dataDir string, c gearkit.Config) (http.Handler, error) {
	g, _, err := New(dataDir, c)
	if err != nil {
		return nil, err
	}
	return Handler(g)
}

func Handler(g *Gear) (http.Handler, error) {
	return gen.NewServer(g,
		gen.WithErrorHandler(gearkit.ErrorHandler),
		gen.WithNotFound(gearkit.NotFound),
		gen.WithMethodNotAllowed(gearkit.MethodNotAllowed),
	)
}

// The server of ogen v1.27.0 checks a request over HTTP against the contract, but nobody one made in the process.
func valid[Q interface{ Validate() error }, R any](ctx context.Context, req Q, f func(context.Context, Q) (*R, error)) (*R, error) {
	if err := req.Validate(); err != nil {
		return nil, &ops.RequestError{Status: http.StatusBadRequest, Code: gearkit.CodeInvalidRequest, Detail: err.Error()}
	}
	return f(ctx, req)
}

func (g *Gear) CreateIndex(ctx context.Context, req *gen.CreateIndexRequest) (*gen.Index, error) {
	return valid(ctx, req, g.store.CreateIndex)
}

func (g *Gear) ListIndexes(ctx context.Context, req *gen.ListIndexesRequest) (*gen.IndexList, error) {
	return valid(ctx, req, g.store.ListIndexes)
}

func (g *Gear) DropIndex(ctx context.Context, req *gen.IndexRequest) (*gen.Dropped, error) {
	return valid(ctx, req, g.store.DropIndex)
}

func (g *Gear) StartRebuild(ctx context.Context, req *gen.StartRebuildRequest) (*gen.Index, error) {
	return valid(ctx, req, g.store.StartRebuild)
}

func (g *Gear) AdvanceRebuild(ctx context.Context, req *gen.AdvanceRebuildRequest) (*gen.RebuildProgress, error) {
	return valid(ctx, req, g.store.AdvanceRebuild)
}

func (g *Gear) SwitchIndex(ctx context.Context, req *gen.SwitchIndexRequest) (*gen.Index, error) {
	return valid(ctx, req, g.store.SwitchIndex)
}

func (g *Gear) CancelRebuild(ctx context.Context, req *gen.IndexRequest) (*gen.Index, error) {
	return valid(ctx, req, g.store.CancelRebuild)
}

func (g *Gear) PutDocuments(ctx context.Context, req *gen.PutDocumentsRequest) (*gen.PutResult, error) {
	return valid(ctx, req, g.store.PutDocuments)
}

func (g *Gear) PutVectors(ctx context.Context, req *gen.PutVectorsRequest) (*gen.PutVectorsResult, error) {
	return valid(ctx, req, g.store.PutVectors)
}

func (g *Gear) DeleteDocuments(ctx context.Context, req *gen.DeleteDocumentsRequest) (*gen.Deleted, error) {
	return valid(ctx, req, g.store.DeleteDocuments)
}

func (g *Gear) ListDocuments(ctx context.Context, req *gen.ListDocumentsRequest) (*gen.DocumentList, error) {
	return valid(ctx, req, g.store.ListDocuments)
}

func (g *Gear) SearchText(ctx context.Context, req *gen.SearchTextRequest) (*gen.TextHits, error) {
	return valid(ctx, req, g.store.SearchText)
}

func (g *Gear) SearchVectors(ctx context.Context, req *gen.SearchVectorsRequest) (*gen.VectorHits, error) {
	return valid(ctx, req, g.store.SearchVectors)
}

func (g *Gear) SearchHybrid(ctx context.Context, req *gen.SearchHybridRequest) (*gen.HybridHits, error) {
	return valid(ctx, req, g.store.SearchHybrid)
}

func (g *Gear) Complete(ctx context.Context, req *gen.CompleteRequest) (*gen.Completions, error) {
	return valid(ctx, req, g.store.Complete)
}

func (g *Gear) NewError(ctx context.Context, err error) *gen.ProblemStatusCode {
	var p gearkit.Problem
	if re, ok := errors.AsType[*ops.RequestError](err); ok {
		p = gearkit.Problem{Status: re.Status, Code: re.Code, Detail: re.Detail}
	} else {
		p = gearkit.ProblemFor(ctx, err)
	}
	return &gen.ProblemStatusCode{StatusCode: p.Status, Response: gen.Problem{
		Type: "about:blank", Status: p.Status, Code: p.Code, Retryable: p.Retryable,
		Detail: gen.NewOptString(p.Detail),
	}}
}

type words struct {
	gear func() (*lexical.Gear, error)
}

func (w words) Simplify(ctx context.Context, texts []string) ([]string, error) {
	g, err := w.gear()
	if err != nil {
		return nil, err
	}
	r, err := g.ConvertChinese(ctx, &lexicalgen.ConvertChineseRequest{Conversion: lexicalgen.ConvertChineseRequestConversionT2s, Values: texts})
	if err != nil {
		return nil, err
	}
	out := make([]string, len(r.Results))
	for i, t := range r.Results {
		out[i] = t.Text
	}
	return out, nil
}

func (w words) Pinyin(ctx context.Context, texts []string) ([][]ops.Syllable, error) {
	g, err := w.gear()
	if err != nil {
		return nil, err
	}
	r, err := g.ToPinyin(ctx, &lexicalgen.PinyinRequest{Values: texts, Style: lexicalgen.NewOptPinyinRequestStyle(lexicalgen.PinyinRequestStyleNone)})
	if err != nil {
		return nil, err
	}
	out := make([][]ops.Syllable, len(r.Results))
	for i, t := range r.Results {
		for _, s := range t.Syllables {
			out[i] = append(out[i], ops.Syllable{Char: s.Char, Reading: s.Pinyin})
		}
	}
	return out, nil
}
