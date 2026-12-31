package jobs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/ingest"
	"github.com/Cameron356/librarry/internal/kavita"
)

// RemotePipeline abstracts the ssh save/ingest + Kavita verification steps so
// job handlers can be tested without a live ssh host. The default
// implementation is the same pipeline the CLI `run` command uses.
type RemotePipeline interface {
	IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error)
	ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error)
	DBStatus(series, num *string) (map[string]any, error)
}

type defaultRemotePipeline struct{}

func (defaultRemotePipeline) IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	return ingest.IngestItem(item, localFile, state, log)
}

func (defaultRemotePipeline) ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	return kavita.ScanAndRefresh(scanWait, refreshWait, log)
}

func (defaultRemotePipeline) DBStatus(series, num *string) (map[string]any, error) {
	return kavita.DBStatus(series, num)
}

func (d *Deps) remotePipeline() RemotePipeline {
	if d.Remote != nil {
		return d.Remote
	}
	return defaultRemotePipeline{}
}

// Remote verification timings mirror the CLI `run` defaults.
var (
	remoteScanWait       = 15.0
	remoteRefreshWait    = 10.0
	remoteVerifyAttempts = 6
	remoteVerifyPoll     = 3 * time.Second
)

func anyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func anyFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		var f float64
		fmt.Sscanf(strings.TrimSpace(t), "%g", &f)
		return f
	case nil:
		return 0
	}
	return 0
}

func anyInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

func anyStringList(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else {
				out = append(out, fmt.Sprintf("%v", e))
			}
		}
	case []string:
		out = append(out, t...)
	}
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
