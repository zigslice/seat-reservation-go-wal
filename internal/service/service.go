package service

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/valyala/fastjson"
	"github.com/zigslice/seat-reservation-go-wal/internal/seats"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Service struct {
	http.Handler
	store  *seats.Store
	cancel context.CancelFunc
	wg     *sync.WaitGroup
}

func New(seatCount int, journal string, syncInterval time.Duration) (*Service, error) {
	n, wal, syncEvery := &seatCount, &journal, &syncInterval
	if *syncEvery <= 0 {
		return nil, fmt.Errorf("sync interval must be positive")
	}
	s, e := seats.Open(*n, *wal)
	if e != nil {
		return nil, e
	}
	type snapshot struct{ all, free []byte }
	var cached atomic.Pointer[snapshot]
	refresh := func() {
		s.Mu.Lock()
		owners := append([]uint64(nil), s.Owners...)
		s.Mu.Unlock()
		all := make([]byte, 0, *n*45)
		free := make([]byte, 0, *n*45)
		all = append(all, '[')
		free = append(free, '[')
		for id := 1; id <= *n; id++ {
			entry := make([]byte, 0, 64)
			entry = append(entry, `{"id":`...)
			entry = strconv.AppendInt(entry, int64(id), 10)
			entry = append(entry, `,"number":"`...)
			num := strconv.AppendInt(nil, int64(id), 10)
			for j := len(num); j < 4; j++ {
				entry = append(entry, '0')
			}
			entry = append(entry, num...)
			entry = append(entry, `","status":`...)
			if owners[id] == 0 {
				entry = append(entry, '1')
			} else {
				entry = append(entry, '0')
			}
			entry = append(entry, '}')
			if id > 1 {
				all = append(all, ',')
			}
			all = append(all, entry...)
			if owners[id] == 0 {
				if len(free) > 1 {
					free = append(free, ',')
				}
				free = append(free, entry...)
			}
		}
		cached.Store(&snapshot{append(all, ']'), append(free, ']')})
	}
	if *n <= 300000 {
		refresh()
	}
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		s.Mu.Lock()
		defer s.Mu.Unlock()
		respond(w, map[string]any{"total": *n, "free": len(s.Free), "occupied": *n - len(s.Free), "journal": *wal != "", "sync_ms": syncEvery.Milliseconds()})
	})
	mux.HandleFunc("GET /api/v1/audit", func(w http.ResponseWriter, r *http.Request) {
		if e := s.Flush(true); e != nil {
			http.Error(w, e.Error(), 503)
			return
		}
		respond(w, s.Audit())
	})
	mux.HandleFunc("GET /api/v1/list", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if raw := r.URL.Query().Get("sample"); raw != "" {
			n, e := strconv.Atoi(raw)
			if e != nil || n < 1 || n > 65536 {
				http.Error(w, "sample must be 1..65536", 400)
				return
			}
			s.Mu.Lock()
			ids := s.Sample(n)
			s.Mu.Unlock()
			b := make([]byte, 0, len(ids)*9+2)
			b = append(b, '[')
			for i, id := range ids {
				if i > 0 {
					b = append(b, ',')
				}
				b = strconv.AppendUint(b, uint64(id), 10)
			}
			b = append(b, ']')
			w.Write(b)
			return
		}
		if snapshot := cached.Load(); snapshot != nil {
			if r.URL.Query().Get("free") == "1" {
				w.Write(snapshot.free)
			} else {
				w.Write(snapshot.all)
			}
			return
		}
		// Bound memory per request; hold the mutex only for a 4096-seat chunk.
		freeOnly := r.URL.Query().Get("free") == "1"
		b := bufio.NewWriterSize(w, 64<<10)
		b.WriteByte('[')
		first := true
		for start := 1; start <= *n; start += 4096 {
			end := min(*n+1, start+4096)
			s.Mu.Lock()
			states := append([]uint64(nil), s.Owners[start:end]...)
			s.Mu.Unlock()
			for j, owner := range states {
				if freeOnly && owner != 0 {
					continue
				}
				if !first {
					b.WriteByte(',')
				}
				first = false
				status := 1
				if owner != 0 {
					status = 0
				}
				fmt.Fprintf(b, `{"id":%d,"number":"%04d","status":%d}`, start+j, start+j, status)
			}
			if b.Flush() != nil {
				return
			}
			if r.Context().Err() != nil {
				return
			}
		}
		b.WriteByte(']')
		b.Flush()
	})
	mux.HandleFunc("POST /api/v1/lock", func(w http.ResponseWriter, r *http.Request) {

		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		number, name, hasUser := decodeLock(r)
		code, b := lockValues(s, number, name, hasUser, nil)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		w.Write(b)
	})
	mux.HandleFunc("GET /api/v1/map", func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		if start < 1 {
			start = 1
		}
		count, _ := strconv.Atoi(r.URL.Query().Get("count"))
		if count < 1 {
			count = 1048576
		}
		count = min(count, 1048576, max(0, *n-start+1))
		bits := make([]byte, (count+7)/8)
		s.Mu.Lock()
		for i := 0; i < count; i++ {
			if s.Owners[start+i] != 0 {
				bits[i/8] |= 1 << (i % 8)
			}
		}
		s.Mu.Unlock()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(bits)
	})
	mux.HandleFunc("GET /status.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public,max-age=86400")
		io.WriteString(w, statusJS)
	})
	mux.HandleFunc("GET /status.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public,max-age=86400")
		io.WriteString(w, statusCSS)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(statusBody)
	})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	if *n <= 300000 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					refresh()
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(*syncEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if e := s.Flush(true); e != nil {
					log.Printf("JOURNAL ERROR: %v", e)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	log.Printf("ready seats=%d recovered=%v wal=%q", *n, s.Audit(), *wal)
	return &Service{mux, s, cancel, &wg}, nil
}
func (s *Service) Close() error { s.cancel(); s.wg.Wait(); return s.store.Close() }

var parsers fastjson.ParserPool

func decodeLock(r *http.Request) (number, name string, hasUser bool) {
	data, e := io.ReadAll(r.Body)
	if e != nil {
		return
	}
	return decodeLockBytes(data)
}
func decodeLockBytes(data []byte) (number, name string, hasUser bool) {
	p := parsers.Get()
	defer parsers.Put(p)
	v, e := p.ParseBytes(data)
	if e != nil || v.Type() != fastjson.TypeObject {
		return
	}
	number = string(v.GetStringBytes("number"))
	u := v.Get("user")
	if u == nil || u.Type() == fastjson.TypeNull {
		return
	}
	hasUser = true
	if u.Type() == fastjson.TypeString {
		name = string(v.GetStringBytes("user"))
	} else {
		name = string(u.MarshalTo(nil))
	}
	return
}

func lockValues(s *seats.Store, number, name string, hasUser bool, scratch []byte) (int, []byte) {
	id := uint64(0)
	if len(number) >= 4 && len(number) <= 8 && !(len(number) > 4 && number[0] == '0') {
		valid := true
		for _, ch := range number {
			if ch < '0' || ch > '9' {
				valid = false
			}
		}
		if valid {
			id, _ = strconv.ParseUint(number, 10, 32)
		}
	}
	if len(name) > 256 {
		return 400, []byte(`{"result":"invalid_user","code":400}`)
	}
	owner := ^uint64(0)
	if strings.HasPrefix(name, "user") {
		raw := strings.TrimPrefix(name, "user")
		v, err := strconv.ParseUint(raw, 10, 62)
		if err == nil && strconv.FormatUint(v, 10) == raw {
			owner = v + 1
			name = ""
		}
	}
	if !hasUser {
		owner--
	}
	s.Mu.Lock()
	code := s.Lock(uint32(id), owner, name)
	s.Mu.Unlock()
	result := "success"
	rc := 0
	if code != 200 {
		rc = code
		result = map[int]string{404: "not_found", 409: "conflict", 503: "unavailable"}[code]
	}
	b := scratch[:0]
	b = append(b, `{"number":`...)
	b = strconv.AppendQuote(b, number)
	b = append(b, `,"result":"`...)
	b = append(b, result...)
	b = append(b, `","code":`...)
	b = strconv.AppendInt(b, int64(rc), 10)
	b = append(b, '}')
	return code, b
}
