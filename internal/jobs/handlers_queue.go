package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/Cameron356/librarry/internal/grab"
	"github.com/Cameron356/librarry/internal/store"
)

// grabEnv builds the grab.Env for a job handler, wiring the job logger and the
// Deps.Remote seam, then applying any test overrides from Deps.GrabEnv.
func grabEnv(d *Deps, l *Logger) *grab.Env {
	var logf func(string)
	if l != nil {
		logf = l.Callback()
	}
	env := &grab.Env{
		DB:     d.DB,
		Cfg:    d.Cfg,
		Box:    d.Box,
		Log:    d.Log,
		Logf:   logf,
		Now:    d.now,
		Remote: d.Remote,
	}
	if d.EnqueueQueueSync != nil {
		env.EnqueueQueueSync = d.EnqueueQueueSync
	}
	if d.GrabEnv != nil {
		cp := *d.GrabEnv
		if cp.DB == nil {
			cp.DB = d.DB
		}
		if cp.Cfg == nil {
			cp.Cfg = d.Cfg
		}
		if cp.Box == nil {
			cp.Box = d.Box
		}
		if cp.Log == nil {
			cp.Log = d.Log
		}
		if cp.Logf == nil {
			cp.Logf = logf
		}
		if cp.Now == nil {
			cp.Now = d.now
		}
		if cp.Remote == nil && d.Remote != nil {
			cp.Remote = d.Remote
		}
		if cp.EnqueueQueueSync == nil && d.EnqueueQueueSync != nil {
			cp.EnqueueQueueSync = d.EnqueueQueueSync
		}
		return &cp
	}
	return env
}

// handleQueueSync runs one real QueueSync tick.
func handleQueueSync(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	env := grabEnv(d, l)
	res, err := env.SyncQueue(ctx)
	if err != nil {
		return nil, err
	}
	m := res.Map()
	l.Logf("queuesync clients_polled=%d rows_polled=%d progressed=%d completed=%d failed=%d blocklisted=%d errors=%d",
		res.ClientsPolled, res.RowsPolled, res.Progressed, res.Completed, res.Failed, res.Blocklisted, res.Errors)
	return m, nil
}

var _ = errors.Is
var _ = fmt.Sprintf
