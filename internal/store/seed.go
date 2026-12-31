package store

import (
	"context"
	"encoding/json"

	"github.com/Cameron356/librarry/internal/config"
)

var seedSettings = []struct{ key, value string }{
	{"scheduler.enabled", "true"},
	{"scheduler.tick_seconds", "15"},
	{"scheduler.RefreshSeries.interval_seconds", "86400"},
	{"scheduler.SearchMissing.interval_seconds", "604800"},
	{"scheduler.RSSSync.interval_seconds", "1209600"},
	{"scheduler.ImportScan.interval_seconds", "120"},
	{"scheduler.Backup.interval_seconds", "86400"},
	{"scheduler.HealthCheck.interval_seconds", "3600"},
	// Phase 5 settings (docs: import + monitoring)
	{"scheduler.NewReleases.interval_seconds", "21600"},
	{"notifications.enabled", "true"},
	{"notifications.webhook_url", `""`},
	{"notifications.on_grab", "true"},
	{"notifications.on_import", "true"},
	{"notifications.on_failure", "true"},
	{"notifications.on_health", "true"},
	{"search.grab_after_search", "true"},
	{"import.preferred_format", `"epub"`},
	{"import.min_pages", "1"},
	{"backup.keep", "7"},
	{"health.probe_cache_seconds", "300"},
	{"ui.title", `"Librarry"`},
	// Phase 3–4 settings (docs/PHASE3-4-SPEC.md §3)
	{"scheduler.QueueSync.interval_seconds", "30"},
	{"indexer.request_timeout_seconds", "20"},
	{"indexer.caps_cache_seconds", "86400"},
	{"search.recall_gate", "0.75"},
	{"search.min_score", "0.1"},
	{"search.allowed_formats", `["epub","pdf","mobi","azw3","azw"]`},
	{"search.automatic_max_per_series", "3"},
	{"search.interactive_default_limit", "25"},
	{"search.dedupe_window_days", "60"},
	{"search.allow_zlib_phone_automatic", "false"},
	{"zlib_phone.quota_exhausted_until", `""`},
	{"grab.max_candidates", "3"},
	{"queue.max_retries", "3"},
	{"queue.retry_backoff", `"30s,2m,10m"`},
	{"queue.client_grace_seconds", "120"},
	{"queue.stall_timeout_minutes", "0"},
	{"blocklist.auto_on_verify_failure", "true"},
}

// Seed inserts default settings and the built-in libgen indexer when absent.
// Existing rows are never overwritten.
func Seed(ctx context.Context, d *DB, cfg *config.Settings) error {
	now := Now()
	for _, s := range seedSettings {
		if _, err := d.DB.ExecContext(ctx,
			`INSERT INTO settings(key, value, updated_at) VALUES(?,?,?)
			 ON CONFLICT(key) DO NOTHING`, s.key, s.value, now); err != nil {
			return err
		}
	}
	var n int
	if err := d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM indexers`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		base := "https://libgen.gl"
		fallback := "https://libgen.bz"
		if cfg != nil {
			if cfg.LibgenBase != "" {
				base = cfg.LibgenBase
			}
			if cfg.LibgenFallback != "" {
				fallback = cfg.LibgenFallback
			}
		}
		extra, _ := json.Marshal(map[string]string{"base_url": base, "fallback_url": fallback})
		if _, err := d.DB.ExecContext(ctx,
			`INSERT INTO indexers(name, kind, priority, enabled, extra, created_at, updated_at)
			 VALUES('libgen','libgen',10,1,?,?,?)`, string(extra), now, now); err != nil {
			return err
		}
	}
	return nil
}
