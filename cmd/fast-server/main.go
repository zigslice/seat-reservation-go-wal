package main

import (
	"flag"
	"github.com/valyala/fasthttp"
	"github.com/zigslice/seat-reservation-go-wal/internal/service"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:19201", "backend address or Unix socket path")
	network := flag.String("network", "tcp", "tcp or unix")
	n := flag.Int("seats", 270, "seat count")
	wal := flag.String("wal", "seats.wal", "journal")
	flag.Parse()
	handler, e := service.New(*n, *wal, 100*time.Millisecond)
	if e != nil {
		log.Fatal(e)
	}
	listener, e := net.Listen(*network, *addr)
	if e != nil {
		log.Fatal(e)
	}
	server := &fasthttp.Server{Handler: handler.FastHandler(), ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxRequestBodySize: 2048, NoDefaultServerHeader: true}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() { <-signals; server.Shutdown() }()
	log.Printf("fast backend ready network=%s addr=%s", *network, *addr)
	if e = server.Serve(listener); e != nil {
		log.Print(e)
	}
	if e = handler.Close(); e != nil {
		log.Fatal(e)
	}
}
