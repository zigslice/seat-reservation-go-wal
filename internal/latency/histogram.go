// Package latency records mergeable nanosecond histograms without retaining
// individual request samples. Buckets have at most 1/64 relative width.
package latency

import (
	"math"
	"math/bits"
	"time"
)

const subBuckets = 64
const buckets = 4096

type Histogram struct {
	Bins            [buckets]uint64
	Count, Min, Max uint64
	Sum             float64
}

func index(v uint64) int {
	if v < subBuckets {
		return int(v)
	}
	e := bits.Len64(v) - 1
	return subBuckets + (e-6)*subBuckets + int((v-(uint64(1)<<e))>>uint(e-6))
}
func upper(i int) uint64 {
	if i < subBuckets {
		return uint64(i)
	}
	e := (i-subBuckets)/subBuckets + 6
	sub := (i - subBuckets) % subBuckets
	return (uint64(1) << e) + (uint64(sub+1) << uint(e-6)) - 1
}
func (h *Histogram) Record(d time.Duration) {
	v := uint64(max(0, d))
	h.Bins[index(v)]++
	h.Count++
	h.Sum += float64(v)
	if h.Count == 1 || v < h.Min {
		h.Min = v
	}
	if v > h.Max {
		h.Max = v
	}
}
func (h *Histogram) Merge(other *Histogram) {
	if other.Count == 0 {
		return
	}
	if h.Count == 0 || other.Min < h.Min {
		h.Min = other.Min
	}
	h.Max = max(h.Max, other.Max)
	h.Count += other.Count
	h.Sum += other.Sum
	for i, n := range other.Bins {
		h.Bins[i] += n
	}
}
func (h *Histogram) Percentile(p float64) uint64 {
	if h.Count == 0 {
		return 0
	}
	rank := uint64(math.Ceil(p * float64(h.Count)))
	rank = max(1, min(rank, h.Count))
	var n uint64
	for i, c := range h.Bins {
		n += c
		if n >= rank {
			return min(upper(i), h.Max)
		}
	}
	return h.Max
}
func (h *Histogram) Summary() map[string]any {
	mean := float64(0)
	if h.Count > 0 {
		mean = h.Sum / float64(h.Count) / 1e6
	}
	sparse := make([][2]uint64, 0)
	for i, n := range h.Bins {
		if n > 0 {
			sparse = append(sparse, [2]uint64{upper(i), n})
		}
	}
	return map[string]any{"count": h.Count, "mean_ms": mean, "min_ms": float64(h.Min) / 1e6, "p50_ms": float64(h.Percentile(.5)) / 1e6, "p95_ms": float64(h.Percentile(.95)) / 1e6, "p99_ms": float64(h.Percentile(.99)) / 1e6, "max_ms": float64(h.Max) / 1e6, "sum_ns": h.Sum, "buckets_upper_ns_count": sparse}
}
