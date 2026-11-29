package runtime

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/adapter/postgres"
	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/resources"
)

// The jobs module puts the history trim on the background lane, once, as a
// per-instance job that needs no cluster lock; a limit outside the job
// policy registers nothing.
func TestRegisterHistoryTrimPutsTheJobOnTheLane(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	budget, err := resources.New(resources.Limits{CPU: 1, IO: 1, Total: 2, Queue: 4})
	if err != nil {
		t.Fatal(err)
	}
	l := newLifetime(logger)
	for _, limit := range []int{0, 101} {
		if err = l.registerHistoryTrim(&postgres.Store{}, budget, limit); !errors.Is(err, domain.ErrInvalid) || l.background != nil {
			t.Fatalf("limit %d registered: %v", limit, err)
		}
	}
	if err = l.registerHistoryTrim(&postgres.Store{}, budget, 20); err != nil || l.background == nil || !slices.Equal(l.background.Kinds(), []string{domain.JobHistoryTrim}) {
		t.Fatalf("history trim not registered: %v", err)
	}
	if err = l.registerHistoryTrim(&postgres.Store{}, budget, 20); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second registration: %v", err)
	}
	other := newLifetime(logger)
	if err = other.registerHistoryTrim(nil, budget, 20); err != nil || !slices.Equal(other.background.Kinds(), []string{domain.JobHistoryTrim}) {
		t.Fatalf("a per-instance job needs no cluster lock: %v", err)
	}
}
