package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fastjson"
	"github.com/zigslice/seat-reservation-go-wal/internal/diagnostics"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type seat struct {
	ID     uint32 `json:"id"`
	Number string `json:"number"`
	Status int    `json:"status"`
}
type audit struct {
	Total        int    `json:"total"`
	Occupied     int    `json:"occupied"`
	Free         int    `json:"free"`
	Hash         string `json:"bitmap_sha256"`
	JournalError string `json:"journal_error"`
}
type counters struct{ Status, List, Lock, Success, Conflict, Errors, Done, Duplicate, Bytes atomic.Int64 }

func main() {
	base := flag.String("base-url", "http://127.0.0.1:19200", "Caddy URL")
	users := flag.Int("users", 300, "logical users")
	workers := flag.Int("concurrency", 2048, "simultaneously active users")
	connections := flag.Int("connections", 256, "maximum simultaneous TCP connections; independent of active users")
	transport := flag.String("transport", "fast", "fast or std HTTP/1.1 client")
	sampleSize := flag.Int("sample-size", 16, "independent uniformly sampled candidates per user")
	measureLatency := flag.Bool("latency", false, "record client-observed request and admitted-user latency; goroutines or pipeline")
	engine := flag.String("engine", "goroutines", "goroutines, lanes or pipeline (last two require sample mode)")
	mode := flag.String("mode", "strict", "strict (full JSON list), sample (per-user sampled list)")
	delay := flag.Duration("delay", 100*time.Millisecond, "list to POST minimum; must be >=100ms")
	out := flag.String("output", "", "JSON result file")
	maxTime := flag.Duration("max-time", 15*time.Minute, "run deadline")
	flag.Parse()
	if *measureLatency && *engine == "lanes" {
		fmt.Fprintln(os.Stderr, "--latency requires --engine goroutines or pipeline")
		os.Exit(2)
	}
	stopProfile, profileError := diagnostics.Start(os.Getenv("SEAT_PROFILE_DIR"), "client")
	if profileError != nil {
		panic(profileError)
	}
	defer stopProfile()
	if (*engine != "goroutines" && *engine != "lanes" && *engine != "pipeline") || (*engine != "goroutines" && *mode != "sample") || (*engine == "pipeline" && *workers > 64*min(*connections, *workers)) || *users < 1 || *workers < 1 || *connections < 1 || *sampleSize < 1 || *sampleSize > 65536 || (*transport != "fast" && *transport != "std") || *delay < 100*time.Millisecond || (*mode != "strict" && *mode != "sample") {
		fmt.Fprintln(os.Stderr, "invalid flags; delay must be >=100ms")
		os.Exit(2)
	}
	tr := &http.Transport{Proxy: nil, MaxIdleConns: *workers + 32, MaxIdleConnsPerHost: *workers + 32, MaxConnsPerHost: *connections, DisableCompression: true, IdleConnTimeout: 2 * time.Minute, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: time.Minute}).DialContext}
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	fast := &fasthttp.Client{MaxConnsPerHost: *connections, MaxConnWaitTimeout: 30 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxIdleConnDuration: 2 * time.Minute, NoDefaultUserAgentHeader: true}
	var minDelay atomic.Int64
	minDelay.Store(1 << 62)

	var c counters
	var latencyStats *latencyRecorder
	if *measureLatency {
		latencyStats = &latencyRecorder{}
	}
	var ackParsers fastjson.ParserPool
	request := func(method, path string, body []byte) ([]byte, int, error) {
		if *transport == "fast" {
			req := fasthttp.AcquireRequest()
			resp := fasthttp.AcquireResponse()
			defer fasthttp.ReleaseRequest(req)
			defer fasthttp.ReleaseResponse(resp)
			req.SetRequestURI(*base + path)
			req.Header.SetMethod(method)
			if method == "POST" {
				req.Header.SetContentType("application/json")
				req.SetBodyRaw(body)
			}
			if e := fast.Do(req, resp); e != nil {
				return nil, 0, e
			}
			c.Bytes.Add(int64(len(resp.Body())))
			var b []byte
			if path != "/status" {
				b = append([]byte(nil), resp.Body()...)
			}
			return b, resp.StatusCode(), nil
		}
		r, e := http.NewRequest(method, *base+path, bytes.NewReader(body))
		if e != nil {
			return nil, 0, e
		}
		if method == "POST" {
			r.Header.Set("Content-Type", "application/json")
		}
		resp, e := client.Do(r)
		if e != nil {
			return nil, 0, e
		}
		defer resp.Body.Close()
		b, e := io.ReadAll(resp.Body)
		c.Bytes.Add(int64(len(b)))
		return b, resp.StatusCode, e
	}
	getAudit := func() (audit, error) {
		var a audit
		b, code, e := request("GET", "/api/v1/audit", nil)
		if e != nil {
			return a, e
		}
		if code != 200 {
			return a, fmt.Errorf("audit HTTP %d", code)
		}
		e = json.Unmarshal(b, &a)
		return a, e
	}
	initial, e := getAudit()
	if e != nil {
		panic(e)
	}
	if initial.Occupied != 0 {
		panic("benchmark requires fresh seats")
	}
	bits := make([]atomic.Uint64, (initial.Total+63)/64)
	mark := func(id uint32) {
		if id < 1 || int(id) > initial.Total {
			c.Errors.Add(1)
			return
		}
		i := id - 1
		mask := uint64(1) << (i % 64)
		for {
			old := bits[i/64].Load()
			if old&mask != 0 {
				c.Duplicate.Add(1)
				break
			}
			if bits[i/64].CompareAndSwap(old, old|mask) {
				break
			}
		}
		c.Success.Add(1)
	}
	var next atomic.Int64
	var exhausted, aborted atomic.Bool
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() { <-signals; aborted.Store(true) }()
	t0 := time.Now()
	if latencyStats != nil {
		latencyStats.runStarted = t0
	}
	deadline := t0.Add(*maxTime)
	finished := make(chan struct{})
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-finished:
				return
			case <-tick.C:
				elapsed := time.Since(t0).Seconds()
				fmt.Printf("elapsed=%.1fs done=%d success=%d conflicts=%d errors=%d requests/s=%.0f\n", elapsed, c.Done.Load(), c.Success.Load(), c.Conflict.Load(), c.Errors.Load(), float64(c.Status.Load()+c.List.Load()+c.Lock.Load())/elapsed)
				if time.Now().After(deadline) {
					aborted.Store(true)
				}
			}
		}
	}()
	if *engine == "lanes" || *engine == "pipeline" {
		runner := runLanes
		if *engine == "pipeline" {
			runner = func(base string, users, active, connections, sampleSize int, delay time.Duration, c *counters, next *atomic.Int64, exhausted, aborted *atomic.Bool, minDelay *atomic.Int64, mark func(uint32)) {
				runPipelineMeasured(base, users, active, connections, sampleSize, delay, c, next, exhausted, aborted, minDelay, mark, latencyStats)
			}
		}
		runner(*base, *users, *workers, *connections, *sampleSize, *delay, &c, &next, &exhausted, &aborted, &minDelay, mark)
	} else {
		var wg sync.WaitGroup
		for w := 0; w < *workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var hist *latencySet
				if latencyStats != nil {
					hist = &latencySet{}
					defer latencyStats.merge(hist)
				}
				for {
					size := 1

					start := int(next.Add(int64(size))) - size
					if start >= *users {
						return
					}
					end := min(*users, start+size)
					if exhausted.Load() {
						c.Done.Add(int64(end - start))
						continue
					}
					if aborted.Load() {
						return
					}
					admittedAt := time.Now()
					pending := make([]int, end-start)
					for i := range pending {
						pending[i] = start + i + 1
					}
					for len(pending) > 0 && !exhausted.Load() && !aborted.Load() {
						attemptStarted := time.Now()
						requestStarted := time.Now()
						_, code, e := request("GET", "/status", nil)
						if hist != nil && e == nil {
							recordResponse(hist, statusLatency, requestStarted, time.Now())
						}
						c.Status.Add(1)
						if e != nil || code != 200 {
							c.Errors.Add(1)
							time.Sleep(50 * time.Millisecond)
							continue
						}
						path := "/api/v1/list?free=1"
						if *mode == "sample" {
							path = fmt.Sprintf("/api/v1/list?sample=%d", *sampleSize)
						}

						requestStarted = time.Now()
						b, code, e := request("GET", path, nil)
						listReceived := time.Now()
						if hist != nil && e == nil {
							recordResponse(hist, listLatency, requestStarted, listReceived)
						}
						c.List.Add(1)
						if e != nil || code != 200 {
							c.Errors.Add(1)
							time.Sleep(50 * time.Millisecond)
							continue
						}
						b = bytes.TrimSpace(b)
						if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
							c.Errors.Add(1)
							continue
						}
						if len(bytes.TrimSpace(b[1:len(b)-1])) == 0 {
							exhausted.Store(true)
							break
						}
						time.Sleep(*delay) // Every attempt, including every conflict retry, waits.
						if aborted.Load() {
							break
						}
						observed := time.Since(listReceived).Nanoseconds()
						for {
							old := minDelay.Load()
							if observed >= old || minDelay.CompareAndSwap(old, observed) {
								break
							}
						}

						var ids []uint32
						if *mode == "strict" {
							key := []byte(`"id":`)
							count := bytes.Count(b, key)
							if count > 0 {
								pick := rand.IntN(count)
								offset := 0
								for i := 0; i <= pick; i++ {
									j := bytes.Index(b[offset:], key)
									if j < 0 {
										c.Errors.Add(1)
										break
									}
									offset += j + len(key)
								}
								var id uint32
								for offset < len(b) && b[offset] >= '0' && b[offset] <= '9' {
									id = id*10 + uint32(b[offset]-'0')
									offset++
								}
								ids = []uint32{id}
							}
						} else {
							if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
								c.Errors.Add(1)
								continue
							}
							if len(b) > 2 {
								pick := rand.IntN(bytes.Count(b, []byte{','}) + 1)
								offset := 1
								for i := 0; i < pick; i++ {
									offset += bytes.IndexByte(b[offset:], ',') + 1
								}
								var id uint32
								for offset < len(b) && b[offset] >= '0' && b[offset] <= '9' {
									id = id*10 + uint32(b[offset]-'0')
									offset++
								}
								ids = []uint32{id}
							}
						}
						if len(ids) == 0 {
							c.Errors.Add(1)
							continue
						}
						id := ids[rand.IntN(len(ids))]
						body := make([]byte, 0, 80)
						body = append(body, `{"number":"`...)
						num := strconv.AppendUint(nil, uint64(id), 10)
						for j := len(num); j < 4; j++ {
							body = append(body, '0')
						}
						body = append(body, num...)
						body = append(body, `","user":"user`...)
						body = strconv.AppendInt(body, int64(pending[0]), 10)
						body = append(body, `"}`...)
						requestStarted = time.Now()
						reply, code, e := request("POST", "/api/v1/lock", body)
						completedAt := time.Now()
						if hist != nil && e == nil {
							recordResponse(hist, lockLatency, requestStarted, completedAt)
							hist[attemptLatency].Record(completedAt.Sub(attemptStarted))
						}
						c.Lock.Add(1)
						if e != nil {
							c.Errors.Add(1)
							continue
						}
						switch code {
						case 200:
							p := ackParsers.Get()
							ack, e := p.ParseBytes(reply)
							ok := e == nil && string(ack.GetStringBytes("result")) == "success"
							ackParsers.Put(p)
							if !ok {
								c.Errors.Add(1)
								continue
							}
							if hist != nil {
								hist[successLockLatency].Record(completedAt.Sub(requestStarted))
								hist[userLatency].Record(completedAt.Sub(admittedAt))
								hist[completionLatency].Record(completedAt.Sub(t0))
							}
							mark(id)
							c.Done.Add(1)
							pending = nil
						case 409:
							if hist != nil {
								hist[conflictLockLatency].Record(completedAt.Sub(requestStarted))
							}
							c.Conflict.Add(1)
						default:
							c.Errors.Add(1)
						}
					}
					if exhausted.Load() {
						c.Done.Add(int64(len(pending)))
					}
				}
			}()
		}
		wg.Wait()
	}
	close(finished)
	simulation := time.Since(t0).Seconds()
	final, e := getAudit()
	if e != nil {
		c.Errors.Add(1)
	}
	raw := make([]byte, (initial.Total+7)/8)
	for i := range bits {
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], bits[i].Load())
		copy(raw[min(i*8, len(raw)):], b[:])
	}
	hash := sha256.Sum256(raw)
	clientHash := hex.EncodeToString(hash[:])
	latencyCountsValid := true
	if latencyStats != nil {
		if err := latencyStats.validate(&c); err != nil {
			fmt.Fprintln(os.Stderr, err)
			latencyCountsValid = false
			c.Errors.Add(1)
		}
	}
	valid := e == nil && !aborted.Load() && c.Errors.Load() == 0 && c.Duplicate.Load() == 0 && final.JournalError == "<nil>" && int64(final.Occupied) == c.Success.Load() && clientHash == final.Hash && c.Success.Load() == int64(min(*users, initial.Total)) && c.Done.Load() == int64(*users)
	result := map[string]any{"mode": *mode, "engine": *engine, "transport": *transport, "connections": *connections, "sample_size": *sampleSize, "minimum_observed_wait_ms": float64(minDelay.Load()) / 1e6, "users": *users, "seats": initial.Total, "concurrency": *workers, "delay_ms": delay.Milliseconds(), "simulation_seconds": simulation, "including_audit_seconds": time.Since(t0).Seconds(), "success": c.Success.Load(), "done": c.Done.Load(), "conflicts": c.Conflict.Load(), "errors": c.Errors.Load(), "duplicates": c.Duplicate.Load(), "status_requests": c.Status.Load(), "list_requests": c.List.Load(), "lock_requests": c.Lock.Load(), "response_bytes": c.Bytes.Load(), "success_per_second": float64(c.Success.Load()) / simulation, "client_bitmap_sha256": clientHash, "server_audit": final, "valid": valid, "aborted": aborted.Load(), "time": time.Now().Format(time.RFC3339)}
	if latencyStats != nil {
		result["latency_enabled"] = true
		result["latency_counts_valid"] = latencyCountsValid
		result["latencies"] = latencyStats.summary()
		result["latency_definition"] = map[string]any{"http": "before per-message serialization to complete response read; includes pipeline buffering, network and head-of-line delay", "successful_user": "admission into an active slot to success response; includes 100ms waits and retries, excludes unadmitted job backlog", "quantiles": "bucket upper bounds, relative bucket width <=1/64; no per-request subsampling", "think_time_in_http_latency": false, "success_completion_since_run_start": "common run start to success response; completion-time distribution if queued users are all submitted at t0"}
	}
	encoded, _ := json.MarshalIndent(result, "", "  ")
	fmt.Println(string(encoded))
	if *out != "" {
		if e = os.WriteFile(*out, append(encoded, '\n'), 0644); e != nil {
			panic(e)
		}
	}
	tr.CloseIdleConnections()
	stopProfile()
	if !valid {
		os.Exit(1)
	}
}
