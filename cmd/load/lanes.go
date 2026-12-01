package main

import (
	"bytes"
	"fmt"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fastjson"
	"math/rand/v2"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type laneAttempt struct {
	user    int
	ids     []uint32
	listed  time.Time
	started time.Time
}

// Each lane owns one HTTP connection and interleaves independent users while
// their individual 100ms timers run. Requests are never batched or pipelined.
func runLanes(base string, users, active, connections, sampleSize int, delay time.Duration, c *counters, next *atomic.Int64, exhausted, aborted *atomic.Bool, minDelay *atomic.Int64, mark func(uint32)) {
	parsed, e := url.Parse(base)
	if e != nil || parsed.Scheme != "http" {
		panic("lanes engine requires an HTTP base URL")
	}
	lanes := min(active, connections)
	var wg sync.WaitGroup
	for lane := 0; lane < lanes; lane++ {
		slots := (active + lanes - 1 - lane) / lanes
		wg.Add(1)
		go func(slots int) {
			defer wg.Done()
			client := &fasthttp.HostClient{Addr: parsed.Host, MaxConns: 1, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, MaxIdleConnDuration: 2 * time.Minute, NoDefaultUserAgentHeader: true}
			defer client.CloseIdleConnections()
			req := fasthttp.AcquireRequest()
			resp := fasthttp.AcquireResponse()
			defer fasthttp.ReleaseRequest(req)
			defer fasthttp.ReleaseResponse(resp)
			request := func(method, target string, body []byte) ([]byte, int, error) {
				req.Reset()
				req.Header.SetMethod(method)
				req.SetRequestURI(target)
				req.ResetBody()
				if method == "POST" {
					req.Header.SetContentType("application/json")
					req.SetBodyRaw(body)
				}
				e := client.Do(req, resp)
				if e != nil {
					return nil, 0, e
				}
				b := resp.Body()
				c.Bytes.Add(int64(len(b)))
				return b, resp.StatusCode(), nil
			}
			pageURL, listURL, lockURL := base+"/status", fmt.Sprintf("%s/api/v1/list?sample=%d", base, sampleSize), base+"/api/v1/lock"
			browse := func(user int) (laneAttempt, bool) {
				for !exhausted.Load() && !aborted.Load() {
					_, code, e := request("GET", pageURL, nil)
					c.Status.Add(1)
					if e != nil || code != 200 {
						c.Errors.Add(1)
						time.Sleep(50 * time.Millisecond)
						continue
					}
					b, code, e := request("GET", listURL, nil)
					c.List.Add(1)
					if e != nil || code != 200 {
						c.Errors.Add(1)
						time.Sleep(50 * time.Millisecond)
						continue
					}
					listed := time.Now()
					b = bytes.TrimSpace(b)
					if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
						c.Errors.Add(1)
						continue
					}
					if len(b) == 2 {
						exhausted.Store(true)
						return laneAttempt{}, false
					}
					ids := make([]uint32, 0, bytes.Count(b, []byte{','})+1)
					var id uint32
					for _, ch := range b[1 : len(b)-1] {
						if ch == ',' {
							ids = append(ids, id)
							id = 0
						} else if ch >= '0' && ch <= '9' {
							id = id*10 + uint32(ch-'0')
						} else {
							c.Errors.Add(1)
							return laneAttempt{}, false
						}
					}
					ids = append(ids, id)
					return laneAttempt{user: user, ids: ids, listed: listed}, true
				}
				return laneAttempt{}, false
			}
			queue := make([]laneAttempt, 0, slots)
			head := 0
			refill := func(user int) bool {
				if user == 0 {
					if exhausted.Load() || aborted.Load() {
						return false
					}
					user = int(next.Add(1))
					if user > users {
						return false
					}
				}
				a, ok := browse(user)
				if ok {
					queue = append(queue, a)
				} else if exhausted.Load() {
					c.Done.Add(1)
				}
				return ok
			}
			for i := 0; i < slots && !exhausted.Load() && !aborted.Load(); i++ {
				if !refill(0) {
					break
				}
			}
			var ackParser fastjson.Parser
			body := make([]byte, 0, 80)
			for head < len(queue) && !exhausted.Load() && !aborted.Load() {
				a := queue[head]
				head++
				if wait := time.Until(a.listed.Add(delay)); wait > 0 {
					time.Sleep(wait)
				}
				if aborted.Load() {
					break
				}
				observed := time.Since(a.listed).Nanoseconds()
				for {
					old := minDelay.Load()
					if observed >= old || minDelay.CompareAndSwap(old, observed) {
						break
					}
				}
				id := a.ids[rand.IntN(len(a.ids))]
				body = body[:0]
				body = append(body, `{"number":"`...)
				num := strconv.AppendUint(nil, uint64(id), 10)
				for j := len(num); j < 4; j++ {
					body = append(body, '0')
				}
				body = append(body, num...)
				body = append(body, `","user":"user`...)
				body = strconv.AppendInt(body, int64(a.user), 10)
				body = append(body, `"}`...)
				reply, code, e := request("POST", lockURL, body)
				c.Lock.Add(1)
				retry := a.user
				if e != nil {
					c.Errors.Add(1)
				} else {
					switch code {
					case 200:
						ack, err := ackParser.ParseBytes(reply)
						if err != nil || string(ack.GetStringBytes("result")) != "success" {
							c.Errors.Add(1)
						} else {
							mark(id)
							c.Done.Add(1)
							retry = 0
						}
					case 409:
						c.Conflict.Add(1)
					default:
						c.Errors.Add(1)
					}
				}
				// Reclaim completed states before appending, keeping memory proportional
				// to active users, never to the 30-million-user job count.
				if head >= slots {
					copy(queue, queue[head:])
					queue = queue[:len(queue)-head]
					head = 0
				}
				refill(retry)
			}
			if exhausted.Load() {
				c.Done.Add(int64(len(queue) - head))
			}
		}(slots)
	}
	wg.Wait()
	if exhausted.Load() {
		claimed := min(int64(users), next.Load())
		c.Done.Add(int64(users) - claimed)
	}
}
