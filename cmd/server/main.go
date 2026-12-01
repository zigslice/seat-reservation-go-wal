package main

import (
	"context"
	"flag"
	"github.com/zigslice/seat-reservation-go-wal/internal/service"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:19201", "backend address")
	n := flag.Int("seats", 270, "seat count")
	wal := flag.String("wal", "seats.wal", "journal path; empty explicitly means volatile")
	interval := flag.Duration("sync-every", 100*time.Millisecond, "group fsync interval")
	flag.Parse()
	handler, e := service.New(*n, *wal, *interval)
	if e != nil {
		log.Fatal(e)
	}
	srv := &http.Server{Addr: *addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	}()
	if e = srv.ListenAndServe(); e != http.ErrServerClosed {
		log.Fatal(e)
	}
	if e = handler.Close(); e != nil {
		log.Fatal(e)
	}
}
