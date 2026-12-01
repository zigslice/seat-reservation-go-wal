package diagnostics

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sync"
)

// Start is opt-in. Profiles are kept per PID so restart verification cannot
// overwrite the CPU trace of the actual measured server.
func Start(dir, label string) (func(), error) {
	if dir == "" {
		return func() {}, nil
	}
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	stem := filepath.Join(dir, fmt.Sprintf("%s-%d", label, os.Getpid()))
	f, e := os.Create(stem + ".cpu.pprof")
	if e != nil {
		return nil, e
	}
	if e = pprof.StartCPUProfile(f); e != nil {
		f.Close()
		return nil, e
	}
	oldMutex := runtime.SetMutexProfileFraction(5)
	runtime.SetBlockProfileRate(1000000)
	var once sync.Once
	return func() {
		once.Do(func() {
			pprof.StopCPUProfile()
			f.Close()
			for _, kind := range []string{"mutex", "block", "allocs"} {
				out, e := os.Create(stem + "." + kind + ".pprof")
				if e == nil {
					pprof.Lookup(kind).WriteTo(out, 0)
					out.Close()
				}
			}
			runtime.SetMutexProfileFraction(oldMutex)
			runtime.SetBlockProfileRate(0)
		})
	}, nil
}
