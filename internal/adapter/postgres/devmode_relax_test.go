package postgres

import (
	"testing"
	"time"

	"github.com/MoYuanCN/Jelee/internal/domain"
	"github.com/MoYuanCN/Jelee/internal/platform/devmode"
)

// TestDevModeImageLockRelaxPostgres is G45.4 relax_image_lock: while the
// toggle is effective a lock no longer wins the served image of a slot (every
// read that selects one: resolve, sources, listing summaries), nothing is
// written, writes keep honouring the lock, and the lock decides again when
// the toggle, the session or a non-capable instance ends it.
func TestDevModeImageLockRelaxPostgres(t *testing.T) {
	f, item := itemImageFixture(t)
	local := itemImageLocal(f, item, "poster.jpg")
	embedded := domain.ItemImageInput{ItemID: item, Type: "Primary", SourceKind: domain.ImageSourceEmbedded, RootID: f.registration.RootID, RelativePath: "movie/Film.mkv"}
	itemImageUpsert(t, f, local)
	itemImageUpsert(t, f, embedded)
	if _, err := f.s.SetItemImageLock(f.ctx, f.a, item, "Primary", 0, domain.ImageSourceEmbedded, true); err != nil {
		t.Fatal(err)
	}
	rows, err := f.s.ListItemImages(f.ctx, f.a, item)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, row := range rows {
		ids[row.SourceKind] = row.ID
	}
	expect := func(label, kind string) {
		t.Helper()
		value, err := f.s.ResolveItemImage(f.ctx, f.a, item, "Primary", 0)
		if err != nil || value.SourceKind != kind {
			t.Fatalf("%s: resolved %q want %q: %v", label, value.SourceKind, kind, err)
		}
		sources, err := f.s.ResolveItemImageSources(f.ctx, f.a, item, "Primary", 0)
		if err != nil || len(sources) != 2 || sources[0].SourceKind != kind {
			t.Fatalf("%s: sources %+v: %v", label, sources, err)
		}
		summaries, err := f.s.ItemImageSummaries(f.ctx, f.a.UserID, []string{item}, 1)
		if err != nil || len(summaries[item]) != 1 || summaries[item][0].ImageID != ids[kind] {
			t.Fatalf("%s: summaries %+v: %v", label, summaries, err)
		}
	}
	expect("locked", domain.ImageSourceEmbedded)

	c, clock := devTestController(t, f.s, devmode.Inputs{EnvFlag: true, ConfigEnabled: true}, time.Hour)
	devEnable(t, f.ctx, c)
	expect("session without toggle", domain.ImageSourceEmbedded)
	if _, err = c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxImageLock, true, devmode.Confirmation{}, "api"); err != nil {
		t.Fatal(err)
	}
	expect("relaxed", domain.ImageSourceLocal)
	// Nothing was written: the lock is still stored, and a scan write of the
	// locked row is still skipped.
	if rows, err = f.s.ListItemImages(f.ctx, f.a, item); err != nil || rows[0].SourceKind != domain.ImageSourceEmbedded || !rows[0].Locked {
		t.Fatalf("lock changed under relaxation: %+v %v", rows, err)
	}
	if result := itemImageUpsert(t, f, embedded); !result.Skipped {
		t.Fatal("a write replaced a locked row under relaxation")
	}
	if _, err = c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxImageLock, false, devmode.Confirmation{}, "api"); err != nil {
		t.Fatal(err)
	}
	expect("toggle off", domain.ImageSourceEmbedded)

	// The session deadline ends it.
	if _, err = c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxImageLock, true, devmode.Confirmation{}, "api"); err != nil {
		t.Fatal(err)
	}
	expect("relaxed again", domain.ImageSourceLocal)
	clock.Advance(time.Hour)
	if err = c.Refresh(f.ctx); err != nil {
		t.Fatal(err)
	}
	expect("after expiry", domain.ImageSourceEmbedded)

	// So does an instance that does not meet the thresholds (production).
	devEnable(t, f.ctx, c)
	if _, err = c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxImageLock, true, devmode.Confirmation{}, "api"); err != nil {
		t.Fatal(err)
	}
	expect("relaxed before production", domain.ImageSourceLocal)
	production, _ := devTestController(t, f.s, devmode.Inputs{Environment: "production", EnvFlag: true, ConfigEnabled: true}, time.Hour)
	if err = production.Startup(f.ctx); err != nil {
		t.Fatal(err)
	}
	expect("production instance", domain.ImageSourceEmbedded)
}

// TestDevModePublicIPRelaxPostgres is G45.4 relax_public_ip_hiding for the
// client control hit list (G47.9): the network is the full address only
// while the toggle is effective; the stored rows never change.
func TestDevModePublicIPRelaxPostgres(t *testing.T) {
	f := newJobFixture(t)
	now := time.Now().UTC().Truncate(time.Minute)
	hits := []domain.ClientHit{
		{Bucket: now, Mode: "default", Action: "pending_approval", Surface: "native", IP: "203.0.113.77", Hits: 1},
		{Bucket: now, Mode: "default", Action: "pending_approval", Surface: "compat", IP: "2001:db8:1:2::9", Hits: 1},
	}
	if err := f.s.RecordClientHits(f.ctx, hits, nil); err != nil {
		t.Fatal(err)
	}
	networks := func() map[string]string {
		t.Helper()
		page, _, err := f.s.ListClientHits(f.ctx, f.a, domain.ClientHitFilter{}, "", 10)
		if err != nil || len(page) != 2 {
			t.Fatalf("hits: %+v %v", page, err)
		}
		out := map[string]string{}
		for _, h := range page {
			out[h.Surface] = h.Network
		}
		return out
	}
	masked := map[string]string{"native": "203.0.113.0/24", "compat": "2001:db8:1::/48"}
	full := map[string]string{"native": "203.0.113.77/32", "compat": "2001:db8:1:2::9/128"}
	check := func(label string, want map[string]string) {
		t.Helper()
		if got := networks(); got["native"] != want["native"] || got["compat"] != want["compat"] {
			t.Fatalf("%s: %v want %v", label, got, want)
		}
	}
	check("production default", masked)
	c, clock := devTestController(t, f.s, devmode.Inputs{EnvFlag: true, ConfigEnabled: true}, time.Hour)
	devEnable(t, f.ctx, c)
	check("session without toggle", masked)
	if _, err := c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxPublicIPHiding, true, devmode.Confirmation{}, "api"); err == nil {
		t.Fatal("dangerous toggle switched on without confirmation")
	}
	if _, err := c.SetToggle(f.ctx, devmode.Actor{}, devmode.RelaxPublicIPHiding, true, devmode.Confirmation{IUnderstand: true}, "api"); err != nil {
		t.Fatal(err)
	}
	check("relaxed", full)
	if syncCount(t, f, `SELECT count(*) FROM audit_logs WHERE event='devmode.toggle_changed' AND after_state->>'toggle'='relax_public_ip_hiding'`) != 1 {
		t.Fatal("toggle change not audited")
	}
	clock.Advance(time.Hour)
	if err := c.Refresh(f.ctx); err != nil {
		t.Fatal(err)
	}
	check("after expiry", masked)
}
