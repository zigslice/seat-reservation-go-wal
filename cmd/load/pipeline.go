package main

import (
	"bufio"
	"bytes"
	"fmt"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fastjson"
	"math/rand/v2"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// runPipeline pipelines separate HTTP messages belonging to DIFFERENT users.
// Every user's page response precedes their list request; all list responses
// precede a >=100ms wait, then each user sends their own independent POST.
func runPipeline(base string, users, active, connections, sampleSize int, delay time.Duration, c *counters, next *atomic.Int64, exhausted, aborted *atomic.Bool, minDelay *atomic.Int64, mark func(uint32)) {
	runPipelineMeasured(base, users, active, connections, sampleSize, delay, c, next, exhausted, aborted, minDelay, mark, nil)
}
func runPipelineMeasured(base string, users, active, connections, sampleSize int, delay time.Duration, c *counters, next *atomic.Int64, exhausted, aborted *atomic.Bool, minDelay *atomic.Int64, mark func(uint32), recorder *latencyRecorder) {
	if recorder != nil && recorder.runStarted.IsZero() {
		recorder.runStarted = time.Now()
	}
	parsed, e := url.Parse(base)
	if e != nil || parsed.Scheme != "http" {
		panic("pipeline engine requires an HTTP base URL")
	}
	lanes := min(active, connections)
	var wg sync.WaitGroup
	for lane := 0; lane < lanes; lane++ {
		slots := (active + lanes - 1 - lane) / lanes
		wg.Add(1)
		go func(slots int) {
			defer wg.Done()
			var hist *latencySet
			if recorder != nil {
				hist = new(latencySet)
				defer recorder.merge(hist)
			}
			phaseStarts := make([]time.Time, slots)
			attemptStarts := make([]time.Time, slots)
			connection, e := net.DialTimeout("tcp", parsed.Host, 10*time.Second)
			if e != nil {
				c.Errors.Add(1)
				aborted.Store(true)
				return
			}
			defer connection.Close()
			writer := bufio.NewWriterSize(connection, 64<<10)
			reader := bufio.NewReaderSize(connection, 64<<10)
			page, list, lock := fasthttp.AcquireRequest(), fasthttp.AcquireRequest(), fasthttp.AcquireRequest()
			defer fasthttp.ReleaseRequest(page)
			defer fasthttp.ReleaseRequest(list)
			defer fasthttp.ReleaseRequest(lock)
			page.SetRequestURI(base + "/status")
			page.Header.SetMethod("GET")
			list.SetRequestURI(fmt.Sprintf("%s/api/v1/list?sample=%d", base, sampleSize))
			list.Header.SetMethod("GET")
			lock.SetRequestURI(base + "/api/v1/lock")
			lock.Header.SetMethod("POST")
			lock.Header.SetContentType("application/json")
			response := fasthttp.AcquireResponse()
			defer fasthttp.ReleaseResponse(response)
			fail := func() { c.Errors.Add(1); aborted.Store(true) }
			read := func() (int, []byte, error) {
				e := response.Read(reader)
				if e != nil {
					return 0, nil, e
				}
				b := response.Body()
				c.Bytes.Add(int64(len(b)))
				return response.StatusCode(), b, nil
			}
			pending := make([]laneAttempt, 0, slots)
			fill := func() {
				for len(pending) < slots && !exhausted.Load() && !aborted.Load() {
					user := int(next.Add(1))
					if user > users {
						break
					}
					started := time.Time{}
					if hist != nil {
						started = time.Now()
					}
					pending = append(pending, laneAttempt{user: user, started: started})
				}
			}
			var ack fastjson.Parser
			body := make([]byte, 0, 80)
			chosen := make([]uint32, slots)
			fill()
			for len(pending) > 0 && !exhausted.Load() && !aborted.Load() {
				connection.SetDeadline(time.Now().Add(30 * time.Second))
				// All these are distinct page requests with distinct HTTP responses.
				good := true
				for i := range pending {
					if hist != nil {
						phaseStarts[i] = time.Now()
						attemptStarts[i] = phaseStarts[i]
					}
					if page.Write(writer) != nil {
						good = false
						break
					}
				}
				if !good || writer.Flush() != nil {
					fail()
					break
				}
				c.Status.Add(int64(len(pending)))
				for i := range pending {
					code, _, e := read()
					if hist != nil && e == nil {
						recordResponse(hist, statusLatency, phaseStarts[i], time.Now())
					}
					if e != nil || code != 200 {
						good = false
						break
					}
				}
				if !good {
					fail()
					break
				}
				// No list request is issued until every corresponding page has arrived.
				for i := range pending {
					if hist != nil {
						phaseStarts[i] = time.Now()
					}
					if list.Write(writer) != nil {
						good = false
						break
					}
				}
				if !good || writer.Flush() != nil {
					fail()
					break
				}
				c.List.Add(int64(len(pending)))
				for i := range pending {
					code, b, e := read()
					if hist != nil && e == nil {
						recordResponse(hist, listLatency, phaseStarts[i], time.Now())
					}
					if e != nil || code != 200 {
						good = false
						break
					}
					pending[i].listed = time.Now()
					b = bytes.TrimSpace(b)
					if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
						good = false
						break
					}
					ids := pending[i].ids[:0]
					var id uint32
					if len(b) > 2 {
						for _, ch := range b[1 : len(b)-1] {
							if ch == ',' {
								ids = append(ids, id)
								id = 0
							} else if ch >= '0' && ch <= '9' {
								id = id*10 + uint32(ch-'0')
							} else {
								good = false
								break
							}
						}
						ids = append(ids, id)
					}
					pending[i].ids = ids
					if len(ids) == 0 {
						exhausted.Store(true)
					}
				}
				if !good {
					fail()
					break
				}
				if exhausted.Load() {
					break
				}
				// Waiting from the LAST list response is deliberately conservative: every
				// user in the wave has individually waited at least the requested duration.
				if wait := time.Until(pending[len(pending)-1].listed.Add(delay)); wait > 0 {
					time.Sleep(wait)
				}
				if aborted.Load() {
					break
				}
				for i, a := range pending {
					observed := time.Since(a.listed).Nanoseconds()
					for {
						old := minDelay.Load()
						if observed >= old || minDelay.CompareAndSwap(old, observed) {
							break
						}
					}
					id := a.ids[rand.IntN(len(a.ids))]
					chosen[i] = id
					lock.ResetBody()
					body = body[:0]
					body = append(body, `{"number":"`...)
					if id < 1000 {
						if id < 100 {
							body = append(body, '0')
						}
						if id < 10 {
							body = append(body, '0')
						}
						body = append(body, '0')
					}
					body = strconv.AppendUint(body, uint64(id), 10)
					body = append(body, `","user":"user`...)
					body = strconv.AppendInt(body, int64(a.user), 10)
					body = append(body, `"}`...)
					lock.SetBodyRaw(body)
					if hist != nil {
						phaseStarts[i] = time.Now()
					}
					if lock.Write(writer) != nil {
						good = false
						break
					}
				}
				if !good || writer.Flush() != nil {
					fail()
					break
				}
				c.Lock.Add(int64(len(pending)))
				retry := pending[:0]
				// Drain every acknowledgement even if another connection observes sold-out.
				for i := 0; i < len(pending); i++ {
					a := pending[i]
					code, b, e := read()
					completed := time.Time{}
					if hist != nil && e == nil {
						completed = time.Now()
						recordResponse(hist, lockLatency, phaseStarts[i], completed)
						hist[attemptLatency].Record(completed.Sub(attemptStarts[i]))
						if code == 200 {
							hist[successLockLatency].Record(completed.Sub(phaseStarts[i]))
						}
						if code == 409 {
							hist[conflictLockLatency].Record(completed.Sub(phaseStarts[i]))
						}
					}
					if e != nil {
						good = false
						break
					}
					switch code {
					case 200:
						v, e := ack.ParseBytes(b)
						if e != nil || string(v.GetStringBytes("result")) != "success" {
							good = false
						} else {
							if hist != nil {
								hist[userLatency].Record(completed.Sub(a.started))
								hist[completionLatency].Record(completed.Sub(recorder.runStarted))
							}
							mark(chosen[i])
							c.Done.Add(1)
						}
					case 409:
						c.Conflict.Add(1)
						retry = append(retry, a)
					default:
						good = false
					}
					if !good {
						break
					}
				}
				if !good {
					fail()
					break
				}
				pending = retry
				fill()
			}
			if exhausted.Load() {
				c.Done.Add(int64(len(pending)))
			}
		}(slots)
	}
	wg.Wait()
	if exhausted.Load() {
		claimed := min(int64(users), next.Load())
		c.Done.Add(int64(users) - claimed)
	}
}
