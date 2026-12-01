package latency

import (
	"testing"
	"time"
)

func TestRanksAndMerge(t *testing.T) {
	var left, right Histogram
	for i := 1; i <= 10000; i++ {
		if i%2 == 0 {
			left.Record(time.Duration(i) * time.Microsecond)
		} else {
			right.Record(time.Duration(i) * time.Microsecond)
		}
	}
	left.Merge(&right)
	if left.Count != 10000 || left.Min != 1000 || left.Max != 10000000 {
		t.Fatal("merge lost samples")
	}
	for _, p := range []float64{.5, .95, .99} {
		got := left.Percentile(p)
		want := uint64(p*10000) * 1000
		if got < want || float64(got) > float64(want)*1.016 {
			t.Fatalf("p=%v got=%d want=%d", p, got, want)
		}
	}
}
func TestBucketEdges(t *testing.T) {
	for e := uint(0); e < 63; e++ {
		for _, v := range []uint64{(uint64(1) << e) - 1, uint64(1) << e, (uint64(1) << e) + 1} {
			i := index(v)
			u := upper(i)
			if u < v {
				t.Fatalf("bucket below value %d %d", v, u)
			}
			if v >= 64 && float64(u-v) > float64(v)/64 {
				t.Fatalf("bucket too wide %d %d", v, u)
			}
		}
	}
	var h Histogram
	if h.Percentile(.99) != 0 {
		t.Fatal("empty")
	}
	h.Record(0)
	if h.Percentile(.99) != 0 {
		t.Fatal("zero")
	}
}
