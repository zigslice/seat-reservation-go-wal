package service

import (
	"bytes"
	"encoding/json"
	"github.com/valyala/fasthttp"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestFastHandlerParity(t *testing.T) {
	s, e := New(270, "", 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	server := &fasthttp.Server{Handler: s.FastHandler()}
	go server.Serve(l)
	defer server.Shutdown()
	base := "http://" + l.Addr().String()
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"number":"0001","user":"user1"}`, 200}, {`{"number":"0001","user":"user1"}`, 200}, {`{"number":"0001","user":"user2"}`, 409},
		{`{"number":"0002"}`, 200}, {`{"number":"0002"}`, 409}, {`{"number":"0003","user":""}`, 200}, {`{"number":"0003","user":""}`, 200}, {`{"number":"00001"}`, 404}, {`{}`, 404},
	} {
		r, e := http.Post(base+"/api/v1/lock", "application/json", bytes.NewBufferString(tc.body))
		if e != nil {
			t.Fatal(e)
		}
		var reply map[string]any
		e = json.NewDecoder(r.Body).Decode(&reply)
		r.Body.Close()
		if e != nil || r.StatusCode != tc.code {
			t.Fatalf("body=%s code=%d reply=%v err=%v", tc.body, r.StatusCode, reply, e)
		}
	}
	r, e := http.Get(base + "/api/v1/list?sample=64")
	if e != nil {
		t.Fatal(e)
	}
	var ids []int
	e = json.NewDecoder(r.Body).Decode(&ids)
	r.Body.Close()
	if e != nil || len(ids) != 64 {
		t.Fatalf("sample: %v", e)
	}
	for _, id := range ids {
		if id <= 3 || id > 270 {
			t.Fatal("sample included invalid seat")
		}
	}
	for _, path := range []string{"/status", "/status.js", "/status.css", "/api/v1/metrics", "/api/v1/audit", "/api/v1/list", "/api/v1/map"} {
		r, e = http.Get(base + path)
		if e != nil {
			t.Fatal(e)
		}
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("path=%s status=%d", path, r.StatusCode)
		}
	}
}

// Above the snapshot threshold, the full compatible list must remain a valid
// streamed JSON array. This exercises chunk boundaries and the native HTTP bridge.
func TestFastLargeListStream(t *testing.T) {
	const n = 300001
	s, e := New(n, "", 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	server := &fasthttp.Server{Handler: s.FastHandler(), IdleTimeout: time.Second}
	go server.Serve(l)
	defer server.Shutdown()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 30 * time.Second}
	r, e := client.Get("http://" + l.Addr().String() + "/api/v1/list?free=1")
	if e != nil {
		t.Fatal(e)
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	opening, e := decoder.Token()
	if e != nil || opening != json.Delim('[') {
		t.Fatalf("invalid array: %v %v", opening, e)
	}
	count := 0
	for decoder.More() {
		var row struct {
			ID     int
			Number string
			Status int
		}
		if e = decoder.Decode(&row); e != nil {
			t.Fatal(e)
		}
		count++
		if row.ID != count || row.Status != 1 || row.Number == "" {
			t.Fatalf("invalid row %d: %+v", count, row)
		}
	}
	closing, e := decoder.Token()
	if e != nil || closing != json.Delim(']') || count != n {
		t.Fatalf("incomplete array count=%d end=%v error=%v", count, closing, e)
	}
}
