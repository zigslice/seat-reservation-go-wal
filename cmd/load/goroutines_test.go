package main

import (
	"context"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/zigslice/seat-reservation-go-wal/internal/service"
)

// Execute the real client entrypoint against real HTTP, including conflict
// retries and exhaustion. This covers the goroutines path used by strict mode.
func TestGoroutinesLatencyAccounting(t *testing.T) {
	for _, mode := range []string{"strict", "sample"} {
		t.Run(mode, func(t *testing.T) {
			handler, err := service.New(27, "", 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			defer handler.Close()
			server := httptest.NewServer(handler)
			defer server.Close()
			output := filepath.Join(t.TempDir(), "result.json")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLoadProcess$", "--", "--base-url", server.URL, "--users", "30", "--concurrency", "8", "--connections", "8", "--mode", mode, "--engine", "goroutines", "--latency", "--output", output, "--max-time", "10s")
			cmd.Env = append(os.Environ(), "SEAT_LOAD_TEST_CHILD=1")
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("client: %v\n%s", err, b)
			}
			b, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Valid       bool    `json:"valid"`
				CountsValid bool    `json:"latency_counts_valid"`
				Wait        float64 `json:"minimum_observed_wait_ms"`
				Latencies   map[string]struct {
					Count int     `json:"count"`
					Min   float64 `json:"min_ms"`
				} `json:"latencies"`
			}
			if err := json.Unmarshal(b, &result); err != nil {
				t.Fatal(err)
			}
			if !result.Valid || !result.CountsValid || result.Wait < 100 || result.Latencies["successful_user"].Count != 27 || result.Latencies["successful_user"].Min < 100 || result.Latencies["attempt_to_lock_response"].Min < 100 {
				t.Fatalf("invalid metrics: %s", b)
			}
		})
	}
}

func TestLoadProcess(t *testing.T) {
	if os.Getenv("SEAT_LOAD_TEST_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			break
		}
	}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	main()
	os.Exit(0)
}
