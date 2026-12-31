package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func TestMigrateV2ToV3Phase5(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	path := filepath.Join(home, "librarry.db")
	config.SetActive(&config.Settings{Home: home, DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := MigrateTo(ctx, d, 2); err != nil {
		t.Fatalf("migrate to v2: %v", err)
	}
	// Existing series row before the phase 5 columns exist (raw v2-compatible insert).
	res, err := d.ExecContext(ctx,
		`INSERT INTO series(name, name_norm, author, monitored, status) VALUES('Levon Cade','levon cade','Chuck Dixon',1,'continuing')`)
	if err != nil {
		t.Fatalf("create v2 series: %v", err)
	}
	sid, _ := res.LastInsertId()
	if err := Migrate(ctx, d); err != nil {
		t.Fatalf("migrate v2->v3: %v", err)
	}
	if v, _ := d.UserVersion(ctx); v != 4 {
		t.Fatalf("user_version=%d want 4", v)
	}
	if st, err := os.Stat(path + ".pre-3"); err != nil || st.Size() == 0 {
		t.Fatalf("pre-3 backup missing: %v", err)
	}
	// New columns exist and existing row survives with defaults.
	got, err := d.GetSeries(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if got.HardcoverID != nil || got.IsCompleted {
		t.Fatalf("phase5 defaults=%+v", got)
	}
	// NewReleases is accepted by the rebuilt jobs CHECK.
	j, _, err := d.EnqueueJob(ctx, JobInput{Name: "NewReleases", TriggerSrc: "manual"})
	if err != nil {
		t.Fatalf("enqueue NewReleases after v3: %v", err)
	}
	if j.Name != "NewReleases" || j.MaxAttempts != 3 {
		t.Fatalf("NewReleases job=%+v", j)
	}
	// notification_events table works.
	ev := &NotificationEvent{Event: "grab", Title: "t", Message: "m", Data: `{"a":1}`, Status: "sent", Channel: "webhook"}
	if err := d.CreateNotificationEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	rows, total, err := d.ListNotificationEvents(ctx, NotificationEventFilter{Limit: 10})
	if err != nil || total != 1 || rows[0].Event != "grab" {
		t.Fatalf("events=%+v total=%d err=%v", rows, total, err)
	}
}
