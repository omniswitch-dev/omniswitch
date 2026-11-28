package telemetry

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

const firstContentBucketCount = 12

func firstContentBuckets() [firstContentBucketCount]float64 {
	return [...]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
}

// StreamFirstContentHistogram records gateway-side time to first streamed
// content. Its zero value is ready to use. A nil instance disables recording.
type StreamFirstContentHistogram struct {
	mu      sync.Mutex
	buckets [firstContentBucketCount]uint64
	count   uint64
	sum     float64
}

// Observe records one completed first-content write.
func (h *StreamFirstContentHistogram) Observe(elapsed time.Duration) {
	if h == nil || elapsed < 0 {
		return
	}
	seconds := elapsed.Seconds()
	bounds := firstContentBuckets()
	bucket := sort.SearchFloat64s(bounds[:], seconds)
	h.mu.Lock()
	defer h.mu.Unlock()
	if bucket < len(h.buckets) {
		h.buckets[bucket]++
	}
	h.count++
	h.sum += seconds
}

// AppendPrometheus appends a snapshot in Prometheus text format. Counts,
// buckets, and sum come from the same snapshot even during concurrent writes.
func (h *StreamFirstContentHistogram) AppendPrometheus(dst []byte) []byte {
	if h == nil {
		return dst
	}
	h.mu.Lock()
	buckets, count, sum := h.buckets, h.count, h.sum
	h.mu.Unlock()

	const name = "omniswitch_stream_first_content_seconds"
	dst = append(dst, "# HELP "+name+" Gateway time to first streamed assistant text or tool call in seconds.\n"...)
	dst = append(dst, "# TYPE "+name+" histogram\n"...)
	var cumulative uint64
	for i, bound := range firstContentBuckets() {
		cumulative += buckets[i]
		dst = fmt.Appendf(dst, name+"_bucket{le=\"%g\"} %d\n", bound, cumulative)
	}
	return fmt.Appendf(dst, name+"_bucket{le=\"+Inf\"} %d\n"+name+"_sum %g\n"+name+"_count %d\n", count, sum, count)
}
