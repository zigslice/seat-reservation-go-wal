package main

import (
	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	_ "github.com/mholt/caddy-l4/layer4"
	_ "github.com/mholt/caddy-l4/modules/l4proxy"
	"github.com/zigslice/seat-reservation-go-wal/internal/service"
	"net/http"
	"time"
)

type SeatHandler struct {
	Seats   int    `json:"seats"`
	WAL     string `json:"wal"`
	service *service.Service
}

func init() { caddy.RegisterModule(SeatHandler{}) }
func (SeatHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.seatbench", New: func() caddy.Module { return new(SeatHandler) }}
}
func (h *SeatHandler) Provision(ctx caddy.Context) error {
	var e error
	h.service, e = service.New(h.Seats, h.WAL, 100*time.Millisecond)
	return e
}
func (h *SeatHandler) Cleanup() error {
	if h.service != nil {
		return h.service.Close()
	}
	return nil
}
func (h *SeatHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	h.service.ServeHTTP(w, r)
	return nil
}
func main() { caddycmd.Main() }
