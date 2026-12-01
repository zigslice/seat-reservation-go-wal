package main

import (
	"github.com/caddyserver/caddy/v2"
	"github.com/mholt/caddy-l4/layer4"
	"github.com/valyala/fasthttp"
	"github.com/zigslice/seat-reservation-go-wal/internal/diagnostics"
	"github.com/zigslice/seat-reservation-go-wal/internal/service"
	"net"
	"os"
	"sync"
	"time"
)

// Caddy accepts and routes each TCP connection; Go serves HTTP on that exact
// connection. This removes both the second proxy hop and per-request net/http
// adapter work without bypassing Caddy's listener or changing client requests.
type NativeSeats struct {
	Seats       int    `json:"seats"`
	BufferSize  int    `json:"buffer_size,omitempty"`
	WAL         string `json:"wal"`
	service     *service.Service
	server      *fasthttp.Server
	mu          sync.Mutex
	connections map[net.Conn]struct{}
	closing     bool
	wg          sync.WaitGroup
	stopProfile func()
}

func init() { caddy.RegisterModule(NativeSeats{}) }
func (NativeSeats) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "layer4.handlers.seatbench", New: func() caddy.Module { return new(NativeSeats) }}
}
func (h *NativeSeats) Provision(ctx caddy.Context) error {
	var e error
	h.stopProfile, e = diagnostics.Start(os.Getenv("SEAT_PROFILE_DIR"), "server")
	if e != nil {
		return e
	}
	h.service, e = service.New(h.Seats, h.WAL, 100*time.Millisecond)
	if e != nil {
		return e
	}
	h.connections = make(map[net.Conn]struct{})
	h.server = &fasthttp.Server{Handler: h.service.FastHandler(), ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxRequestBodySize: 2048, NoDefaultServerHeader: true, ReadBufferSize: h.BufferSize, WriteBufferSize: h.BufferSize}
	return nil
}
func (h *NativeSeats) Handle(cx *layer4.Connection, next layer4.Handler) error {
	h.mu.Lock()
	if h.closing {
		h.mu.Unlock()
		return net.ErrClosed
	}
	h.connections[cx] = struct{}{}
	h.wg.Add(1)
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.connections, cx); h.mu.Unlock(); h.wg.Done() }()
	return h.server.ServeConn(cx)
}
func (h *NativeSeats) Cleanup() error {
	if h.stopProfile != nil {
		defer h.stopProfile()
	}
	h.mu.Lock()
	h.closing = true
	for connection := range h.connections {
		connection.Close()
	}
	h.mu.Unlock()
	h.wg.Wait()
	if h.service != nil {
		return h.service.Close()
	}
	return nil
}

var _ layer4.NextHandler = (*NativeSeats)(nil)
var _ caddy.Provisioner = (*NativeSeats)(nil)
var _ caddy.CleanerUpper = (*NativeSeats)(nil)
