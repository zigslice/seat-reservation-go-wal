package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Observe actual HTTP traffic: each lane must browse separately for every
// attempt, retain connection reuse across GET/POST, and never order before 100ms.
func TestLanesWireProtocolAndWait(t *testing.T)    { testWireProtocol(t, runLanes) }
func TestPipelineWireProtocolAndWait(t *testing.T) { testWireProtocol(t, runPipeline) }
func testWireProtocol(t *testing.T, run func(string, int, int, int, int, time.Duration, *counters, *atomic.Int64, *atomic.Bool, *atomic.Bool, *atomic.Int64, func(uint32))) {
	var mu sync.Mutex
	free := map[uint32]bool{}
	for id := uint32(1); id <= 18; id++ {
		free[id] = true
	}
	browsed := map[string][]time.Time{}
	var pages, lists, orders int
	var early, missing bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/status":
			pages++
			fmt.Fprint(w, "<html>seats</html>")
		case "/api/v1/list":
			lists++
			ids := []uint32{}
			for id := range free {
				ids = append(ids, id)
			}
			if len(ids) > 0 {
				browsed[r.RemoteAddr] = append(browsed[r.RemoteAddr], time.Now())
			}
			json.NewEncoder(w).Encode(ids)
		case "/api/v1/lock":
			orders++
			times := browsed[r.RemoteAddr]
			if len(times) == 0 {
				missing = true
			} else {
				if time.Since(times[0]) < 100*time.Millisecond {
					early = true
				}
				browsed[r.RemoteAddr] = times[1:]
			}
			var req struct{ Number string }
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			id, _ := strconv.ParseUint(req.Number, 10, 32)
			if !free[uint32(id)] {
				w.WriteHeader(409)
				fmt.Fprint(w, `{"result":"conflict"}`)
				return
			}
			delete(free, uint32(id))
			fmt.Fprint(w, `{"result":"success"}`)
		default:
			w.WriteHeader(404)
		}
	})
	server := httptest.NewUnstartedServer(handler)
	server.Config.ReadTimeout = time.Second
	server.Start()
	defer server.Close()
	var c counters
	var next, minDelay atomic.Int64
	var exhausted, aborted atomic.Bool
	minDelay.Store(1 << 62)
	timer := time.AfterFunc(5*time.Second, func() { aborted.Store(true) })
	defer timer.Stop()
	run(server.URL, 20, 6, 2, 4, 100*time.Millisecond, &c, &next, &exhausted, &aborted, &minDelay, func(id uint32) { c.Success.Add(1) })
	mu.Lock()
	defer mu.Unlock()
	if aborted.Load() || early || missing || pages != lists || orders < 18 || c.Success.Load() != 18 || c.Done.Load() != 20 || c.Errors.Load() != 0 || len(free) != 0 {
		t.Fatalf("aborted=%v early=%v missing=%v requests=%d/%d/%d success=%d done=%d errors=%d free=%d", aborted.Load(), early, missing, pages, lists, orders, c.Success.Load(), c.Done.Load(), c.Errors.Load(), len(free))
	}
}

func TestPipelineLatencyAccounting(t *testing.T) {
	var recorder latencyRecorder
	testWireProtocol(t, func(base string, users, active, connections, sampleSize int, delay time.Duration, c *counters, next *atomic.Int64, exhausted, aborted *atomic.Bool, minDelay *atomic.Int64, mark func(uint32)) {
		runPipelineMeasured(base, users, active, connections, sampleSize, delay, c, next, exhausted, aborted, minDelay, mark, &recorder)
		if e := recorder.validate(c); e != nil {
			t.Fatal(e)
		}
		if recorder.total[userLatency].Min < uint64(100*time.Millisecond) || recorder.total[attemptLatency].Min < uint64(100*time.Millisecond) {
			t.Fatal("think time missing from workflow timing")
		}
	})
}
