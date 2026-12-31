package grab

import (
	"fmt"

	"github.com/Cameron356/librarry/internal/store"
)

// Queue statuses used by the phase-4 state machine.
const (
	StatusPending     = "pending"
	StatusQueued      = "queued"
	StatusSearching   = "searching"
	StatusDownloading = "downloading"
	StatusImporting   = "importing"
	StatusCompleted   = "completed"
	StatusFailed      = "failed"
	StatusCancelled   = "cancelled"
	StatusPaused      = "paused"
)

var allowedTransitions = map[string]map[string]bool{
	StatusPending:     {StatusQueued: true, StatusSearching: true, StatusFailed: true, StatusCancelled: true},
	StatusQueued:      {StatusDownloading: true, StatusImporting: true, StatusCompleted: true, StatusFailed: true, StatusCancelled: true, StatusPaused: true},
	StatusSearching:   {StatusQueued: true, StatusFailed: true, StatusCancelled: true},
	StatusDownloading: {StatusImporting: true, StatusCompleted: true, StatusFailed: true, StatusCancelled: true, StatusPaused: true},
	StatusImporting:   {StatusImporting: true, StatusCompleted: true, StatusFailed: true, StatusCancelled: true},
	StatusPaused:      {StatusDownloading: true, StatusQueued: true, StatusImporting: true, StatusFailed: true, StatusCancelled: true},
}

// canonical transitions: pending -> queued -> downloading -> importing -> completed;
// any non-terminal -> cancelled/failed; paused reserved.
func mustTransition(from, to string) error {
	if from == to {
		return nil
	}
	if from == StatusCompleted || from == StatusFailed || from == StatusCancelled {
		return fmt.Errorf("invalid queue transition %s -> %s", from, to)
	}
	if m, ok := allowedTransitions[from]; ok && m[to] {
		return nil
	}
	return fmt.Errorf("invalid queue transition %s -> %s", from, to)
}

// setStatus transitions a queue row and persists it. A completed row requires
// verified=true and a library path; callers set those before calling.
func setStatus(qi *store.QueueItem, to string) error {
	if err := mustTransition(qi.Status, to); err != nil {
		return err
	}
	qi.Status = to
	return nil
}
