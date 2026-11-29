package postgres

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// jitRecorder is a pgx tracer that records every statement with whether
// it ran inside a transaction that had switched JIT off.
type jitRecorder struct {
	mu   sync.Mutex
	off  map[*pgx.Conn]bool
	runs []jitRun
}

type jitRun struct {
	sql string
	off bool
}

func (r *jitRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	sql := strings.TrimSpace(data.SQL)
	switch lower := strings.ToLower(sql); {
	case strings.HasPrefix(lower, "begin"):
		r.off[conn] = false
	case lower == "set local jit=off":
		r.off[conn] = true
	case lower == "commit" || lower == "rollback":
		delete(r.off, conn)
	default:
		r.runs = append(r.runs, jitRun{sql: sql, off: r.off[conn]})
	}
	return ctx
}

func (r *jitRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take returns the statements recorded since the last call.
func (r *jitRecorder) take() []jitRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := r.runs
	r.runs = nil
	return runs
}

// tracedStore opens a second store on the schema of s whose statements r
// records.
func tracedStore(t *testing.T, ctx context.Context, s *Store, r *jitRecorder) *Store {
	t.Helper()
	cfg := s.Pool.Config()
	cfg.ConnConfig.Tracer = r
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{Pool: pool}
}

// TestReadWithoutJITTurnsJITOff checks the helper of the browse reads: the
// read sees jit off inside a read-only transaction, the connection keeps
// its own setting afterwards, and the read's error comes back as it is.
func TestReadWithoutJITTurnsJITOff(t *testing.T) {
	ctx, s, _ := accountTestStore(t)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// The session default is on, whatever the server's configuration.
	if _, err = conn.Exec(ctx, `SET jit=on`); err != nil {
		t.Fatal(err)
	}
	inside, err := readWithoutJIT(ctx, conn, func(tx pgx.Tx) (string, error) {
		var jit string
		err := tx.QueryRow(ctx, `SELECT current_setting('jit')`).Scan(&jit)
		return jit, storageError(err)
	})
	if err != nil || inside != "off" {
		t.Fatalf("inside the read: jit=%q %v", inside, err)
	}
	var after string
	if err = conn.QueryRow(ctx, `SELECT current_setting('jit')`).Scan(&after); err != nil || after != "on" {
		t.Fatalf("after the read: jit=%q %v", after, err)
	}
	if _, err = readWithoutJIT(ctx, conn, func(pgx.Tx) (int, error) { return 0, domain.ErrNotFound }); err != domain.ErrNotFound {
		t.Fatalf("read error: %v", err)
	}
	if _, err = readWithoutJIT(ctx, conn, func(tx pgx.Tx) (int, error) {
		_, err := tx.Exec(ctx, `CREATE TEMP TABLE read_jit_probe(a int)`)
		return 0, storageError(err)
	}); err == nil {
		t.Fatal("a write succeeded inside the read-only transaction")
	}
	if err = conn.QueryRow(ctx, `SELECT current_setting('jit')`).Scan(&after); err != nil || after != "on" {
		t.Fatalf("after a failed read: jit=%q %v", after, err)
	}
}

// TestBrowseReadsRunWithoutJIT checks that every statement of the browse
// listings runs inside a transaction with JIT off (P1-1): their correlated
// subqueries push the estimated cost past the JIT thresholds, and compiling
// them costs far more than running them (docs/access-control.md).
func TestBrowseReadsRunWithoutJIT(t *testing.T) {
	f := newCatalogDetailsFixture(t)
	recorder := &jitRecorder{off: map[*pgx.Conn]bool{}}
	traced := tracedStore(t, f.ctx, f.s, recorder)
	user := f.viewerA.UserID
	for _, tc := range []struct {
		name string
		read func() error
	}{
		{"browse all", func() error {
			_, err := traced.BrowseItems(f.ctx, user, domain.BrowseQuery{Limit: 10})
			return err
		}},
		{"browse children past the end", func() error {
			_, err := traced.BrowseItems(f.ctx, user, domain.BrowseQuery{Scope: domain.BrowseParent, ParentID: f.series, Offset: 5, Limit: 10})
			return err
		}},
		{"resume past the end", func() error {
			_, err := traced.ListResume(f.ctx, user, domain.ResumeQuery{Offset: 5, Limit: 10})
			return err
		}},
		{"episodes past the end", func() error {
			_, err := traced.ListEpisodes(f.ctx, user, domain.EpisodeQuery{SeriesID: f.series, Offset: 5, Limit: 10})
			return err
		}},
		{"next up past the end", func() error {
			_, err := traced.ListNextUp(f.ctx, user, domain.NextUpQuery{SeriesID: f.series, Resumable: true, Offset: 5, Limit: 10})
			return err
		}},
	} {
		recorder.take()
		if err := tc.read(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		runs := recorder.take()
		if len(runs) == 0 {
			t.Fatalf("%s: no statement traced", tc.name)
		}
		for _, run := range runs {
			if !run.off {
				t.Errorf("%s: statement ran with JIT on: %.60s", tc.name, run.sql)
			}
		}
	}
}
