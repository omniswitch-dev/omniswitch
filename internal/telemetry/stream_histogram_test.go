package telemetry

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFirstContentHistogramPrometheusBuckets(t *testing.T) {
	var histogram StreamFirstContentHistogram
	histogram.Observe(10 * time.Millisecond)
	histogram.Observe(25 * time.Millisecond)
	histogram.Observe(26 * time.Millisecond)
	histogram.Observe(61 * time.Second)
	got := string(histogram.AppendPrometheus(nil))
	for _, line := range []string{
		"# TYPE omniswitch_stream_first_content_seconds histogram",
		`omniswitch_stream_first_content_seconds_bucket{le="0.01"} 1`,
		`omniswitch_stream_first_content_seconds_bucket{le="0.025"} 2`,
		`omniswitch_stream_first_content_seconds_bucket{le="0.05"} 3`,
		`omniswitch_stream_first_content_seconds_bucket{le="60"} 3`,
		`omniswitch_stream_first_content_seconds_bucket{le="+Inf"} 4`,
		"omniswitch_stream_first_content_seconds_count 4",
		"omniswitch_stream_first_content_seconds_sum 61.061",
	} {
		if !strings.Contains(got, line+"\n") {
			t.Errorf("missing %q in:\n%s", line, got)
		}
	}
}

func TestFirstContentHistogramConcurrentObservations(t *testing.T) {
	var histogram StreamFirstContentHistogram
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 50 {
				histogram.Observe(500 * time.Millisecond)
				histogram.AppendPrometheus(nil)
			}
		})
	}
	workers.Wait()
	got := string(histogram.AppendPrometheus(nil))
	if !strings.Contains(got, `omniswitch_stream_first_content_seconds_bucket{le="0.5"} 400`+"\n") ||
		!strings.Contains(got, "omniswitch_stream_first_content_seconds_count 400\n") ||
		!strings.Contains(got, "omniswitch_stream_first_content_seconds_sum 200\n") {
		t.Fatalf("concurrent observations lost samples:\n%s", got)
	}
}
