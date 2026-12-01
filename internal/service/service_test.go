package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPProtocolAndSnapshot(t *testing.T) {
	s, e := New(270, "", 100*time.Millisecond)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	server := httptest.NewServer(s)
	defer server.Close()
	post := func(body string, want int) {
		t.Helper()
		r, e := http.Post(server.URL+"/api/v1/lock", "application/json", bytes.NewBufferString(body))
		if e != nil {
			t.Fatal(e)
		}
		defer r.Body.Close()
		if r.StatusCode != want {
			b, _ := io.ReadAll(r.Body)
			t.Fatalf("%s: HTTP %d: %s", body, r.StatusCode, b)
		}
	}
	post(`{"number":"0001","user":"user1"}`, 200)
	post(`{"number":"0001","user":"user1"}`, 200)
	post(`{"number":"0001","user":"user2"}`, 409)
	post(`{"number":"0002","user":""}`, 200)
	post(`{"number":"0002","user":""}`, 200)
	post(`{"number":"0003"}`, 200)
	post(`{"number":"0003"}`, 409)
	for _, body := range []string{`{}`, `{"number":"1"}`, `{"number":"00001"}`, `{"number":"9999"}`, `{"number":1}`, `not-json`} {
		post(body, 404)
	}
	r, e := http.Get(server.URL + "/api/v1/list?sample=64")
	if e != nil {
		t.Fatal(e)
	}
	var ids []int
	e = json.NewDecoder(r.Body).Decode(&ids)
	r.Body.Close()
	if e != nil || len(ids) != 64 {
		t.Fatal("invalid sampled list")
	}
	for _, id := range ids {
		if id <= 3 || id > 270 {
			t.Fatal("occupied/invalid sampled id")
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		r, e = http.Get(server.URL + "/api/v1/list?free=1")
		if e != nil {
			t.Fatal(e)
		}
		var list []struct {
			ID     int
			Status int
		}
		e = json.NewDecoder(r.Body).Decode(&list)
		r.Body.Close()
		if e != nil {
			t.Fatal(e)
		}
		if len(list) == 267 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stale list beyond 1s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
