package runtime

import (
	"context"
	"log/slog"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/platform/devmode"
)

type wireTMDB struct{ enabled func() bool }

func (w *wireTMDB) UseDevMock(enabled func() bool) { w.enabled = enabled }

type wireLogs struct{ sql, body, ip func() bool }

func (w *wireLogs) SetDeveloperLogging(sql, body func() bool) { w.sql, w.body = sql, body }
func (w *wireLogs) SetDeveloperClientIP(on func() bool)       { w.ip = on }

// TestDevTogglesNeverApplyInProduction is G45.8 for the process-wide
// switches: with a shared session that has debug_mock_external,
// relax_public_ip_hiding and the developer logs on, the switches wired into
// the TMDB adapter (and, through the same Effective, the image fetch mock)
// and the log router report false on every instance that does not meet its
// own thresholds, and true only on a capable one.
func TestDevTogglesNeverApplyInProduction(t *testing.T) {
	ctx := context.Background()
	store := devmode.NewMemoryStore()
	capableInputs := devmode.Inputs{EnvFlag: true, ConfigEnabled: true}
	owner, err := devmode.NewController(devmode.ControllerOptions{Store: store, Local: capableInputs, Available: devmode.Toggles()})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := owner.IssueToken(ctx, devmode.Actor{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Enable(ctx, devmode.Actor{}, token, "cli", "", 0); err != nil {
		t.Fatal(err)
	}
	for _, toggle := range []devmode.Toggle{devmode.DebugMockExternal, devmode.RelaxPublicIPHiding, devmode.DebugSQLLogging, devmode.DebugBodyLogging} {
		if _, err = owner.SetToggle(ctx, devmode.Actor{}, toggle, true, devmode.Confirmation{IUnderstand: true}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		local devmode.Inputs
		want  bool
	}{
		{"capable", capableInputs, true},
		{"production", devmode.Inputs{Environment: "production", EnvFlag: true, ConfigEnabled: true}, false},
		{"production image", devmode.Inputs{ProductionImage: true, EnvFlag: true, ConfigEnabled: true}, false},
		{"flag only", devmode.Inputs{EnvFlag: true}, false},
		{"config only", devmode.Inputs{ConfigEnabled: true}, false},
		{"default", devmode.Inputs{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, err := devmode.NewController(devmode.ControllerOptions{Store: store, Local: tc.local, Available: devmode.Toggles()})
			if err != nil {
				t.Fatal(err)
			}
			// Refresh loads the shared session without switching it off,
			// so the instance sees every toggle stored as on.
			if err = ctrl.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			life := newLifetime(slog.New(slog.DiscardHandler))
			tmdb, logs := &wireTMDB{}, &wireLogs{}
			life.tmdb, life.devLogs = tmdb, logs
			wireDevToggles(ctrl, life)
			if tmdb.enabled == nil || logs.ip == nil || logs.sql == nil || logs.body == nil {
				t.Fatal("switches not wired")
			}
			for name, on := range map[string]func() bool{"tmdb mock": tmdb.enabled, "image mock": func() bool { return ctrl.Effective(devmode.DebugMockExternal) },
				"client ip": logs.ip, "sql log": logs.sql, "body log": logs.body} {
				if on() != tc.want {
					t.Errorf("%s: %v want %v", name, on(), tc.want)
				}
			}
		})
	}
}
