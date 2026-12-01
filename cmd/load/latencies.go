package main

import (
	"fmt"
	"github.com/zigslice/seat-reservation-go-wal/internal/latency"
	"sync"
	"time"
)

const (
	statusLatency = iota
	listLatency
	lockLatency
	successLockLatency
	conflictLockLatency
	httpLatency
	attemptLatency
	userLatency
	completionLatency
	latencyKinds
)

var latencyNames = [latencyKinds]string{"status", "list", "lock_all", "lock_200", "lock_409", "http_all", "attempt_to_lock_response", "successful_user", "success_completion_since_run_start"}

type latencySet [latencyKinds]latency.Histogram
type latencyRecorder struct {
	mu         sync.Mutex
	total      latencySet
	runStarted time.Time
}

func (r *latencyRecorder) merge(local *latencySet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range local {
		r.total[i].Merge(&local[i])
	}
}
func (r *latencyRecorder) summary() map[string]any {
	out := map[string]any{}
	for i, name := range latencyNames {
		out[name] = r.total[i].Summary()
	}
	return out
}
func recordResponse(h *latencySet, kind int, started, ended time.Time) {
	h[kind].Record(ended.Sub(started))
	h[httpLatency].Record(ended.Sub(started))
}

func (r *latencyRecorder) validate(c *counters) error {
	expected := [latencyKinds]uint64{uint64(c.Status.Load()), uint64(c.List.Load()), uint64(c.Lock.Load()), uint64(c.Success.Load()), uint64(c.Conflict.Load()), uint64(c.Status.Load() + c.List.Load() + c.Lock.Load()), uint64(c.Lock.Load()), uint64(c.Success.Load()), uint64(c.Success.Load())}
	for i, n := range expected {
		if r.total[i].Count != n {
			return fmt.Errorf("latency sample count %s=%d, expected %d", latencyNames[i], r.total[i].Count, n)
		}
	}
	return nil
}
