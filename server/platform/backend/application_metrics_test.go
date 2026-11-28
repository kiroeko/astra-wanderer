package backend

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestApplicationMetricsPrometheus(t *testing.T) {
	var registry ApplicationMetrics
	counter, err := registry.RegisterCounter("room_starts")
	if err != nil {
		t.Fatal(err)
	}
	gauge, err := registry.RegisterGauge("active_objects")
	if err != nil {
		t.Fatal(err)
	}
	bounds := []time.Duration{250 * time.Millisecond, time.Second}
	histogram, err := registry.RegisterDurationHistogram("work_duration", bounds)
	if err != nil {
		t.Fatal(err)
	}
	bounds[0] = 100 * time.Millisecond
	if !gauge.Set(-2.5) || gauge.Set(math.NaN()) || gauge.Set(math.Inf(1)) {
		t.Fatal("gauge did not accept only finite values")
	}
	if histogram.Observe(-time.Nanosecond) {
		t.Fatal("negative duration was recorded")
	}
	for _, duration := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, 2 * time.Second} {
		if !histogram.Observe(duration) {
			t.Fatalf("duration rejected: %s", duration)
		}
	}
	counter.Add(math.MaxUint64 - 1)
	counter.Add(2)

	var data strings.Builder
	registry.writePrometheus(&data)
	want := "# TYPE astra_app_active_objects gauge\nastra_app_active_objects -2.5\n" +
		"# TYPE astra_app_room_starts_total counter\nastra_app_room_starts_total 18446744073709551615\n" +
		"# TYPE astra_app_work_duration_seconds histogram\n" +
		"astra_app_work_duration_seconds_bucket{le=\"0.25\"} 1\n" +
		"astra_app_work_duration_seconds_bucket{le=\"1\"} 2\n" +
		"astra_app_work_duration_seconds_bucket{le=\"+Inf\"} 3\n" +
		"astra_app_work_duration_seconds_sum 2.75\nastra_app_work_duration_seconds_count 3\n"
	if got := data.String(); got != want {
		t.Fatalf("unexpected Prometheus format:\n%s", got)
	}
}

func TestApplicationMetricsBoundsAndRegistration(t *testing.T) {
	var registry ApplicationMetrics
	for _, name := range []string{"", "3start", "Room", "room.start", "room{id}", strings.Repeat("a", 65)} {
		if _, err := registry.RegisterGauge(name); err == nil {
			t.Fatalf("invalid name %q was accepted", name)
		}
	}
	for _, bounds := range [][]time.Duration{nil, {0}, {time.Second, time.Second}, {time.Second, time.Millisecond}, make([]time.Duration, 17)} {
		if _, err := registry.RegisterDurationHistogram("duration", bounds); err == nil {
			t.Fatalf("invalid histogram bounds %v were accepted", bounds)
		}
	}
	if _, err := registry.RegisterCounter("requests"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.RegisterGauge("requests"); err == nil {
		t.Fatal("counter and gauge shared the same registered name")
	}
	if _, err := registry.RegisterGauge("requests_total"); err == nil {
		t.Fatal("a gauge collided with the exported counter")
	}
	if _, err := registry.RegisterGauge("duration_seconds_bucket"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.RegisterDurationHistogram("duration", []time.Duration{time.Second}); err == nil {
		t.Fatal("histogram bucket collided with the exported gauge")
	}
	for i := 2; i < maxApplicationMetrics; i++ {
		if _, err := registry.RegisterGauge(fmt.Sprintf("metric_%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.RegisterGauge("too_many"); err == nil {
		t.Fatal("the registry allowed another family past its limit")
	}
	var data strings.Builder
	registry.writePrometheus(&data)
	if strings.Count(data.String(), "# TYPE ") != maxApplicationMetrics ||
		!strings.Contains(data.String(), "astra_app_requests_total 0\n") {
		t.Fatal("invalid registration affected the output or its bound")
	}
}

func TestApplicationMetricsConcurrentUpdatesAndScrapes(t *testing.T) {
	var registry ApplicationMetrics
	counter, err := registry.RegisterCounter("crops")
	if err != nil {
		t.Fatal(err)
	}
	gauge, err := registry.RegisterGauge("plot_capacity")
	if err != nil {
		t.Fatal(err)
	}
	histogram, err := registry.RegisterDurationHistogram("crop_time", []time.Duration{250 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	registry.seal()
	if _, err := registry.RegisterCounter("late"); err == nil {
		t.Fatal("a sealed registry registered another instrument")
	}
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 25 {
				counter.Add(1)
				gauge.Set(6)
				histogram.Observe(250 * time.Millisecond)
				var discard strings.Builder
				registry.writePrometheus(&discard)
			}
		})
	}
	workers.Wait()
	var data strings.Builder
	registry.writePrometheus(&data)
	for _, want := range []string{
		"astra_app_crops_total 200\n", "astra_app_plot_capacity 6\n",
		"astra_app_crop_time_seconds_bucket{le=\"0.25\"} 200\n",
		"astra_app_crop_time_seconds_sum 50\n", "astra_app_crop_time_seconds_count 200\n",
	} {
		if !strings.Contains(data.String(), want) {
			t.Fatalf("missing %q:\n%s", want, data.String())
		}
	}
}

func TestApplicationMetricsStaticLabelSeries(t *testing.T) {
	var registry ApplicationMetrics
	labels := []ApplicationMetricLabel{{Key: "operation", Value: "join"}, {Key: "mode", Value: "farm"}}
	farm, err := registry.RegisterCounter("seats", labels...)
	if err != nil {
		t.Fatal(err)
	}
	labels[0].Value = "changed"
	expedition, err := registry.RegisterCounter("seats", ApplicationMetricLabel{"mode", "forest-chamber"}, ApplicationMetricLabel{"operation", "join"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.RegisterCounter("seats", ApplicationMetricLabel{"mode", "farm"}, ApplicationMetricLabel{"operation", "join"}); err == nil {
		t.Fatal("the same predeclared series was duplicated in a different label order")
	}
	if _, err := registry.RegisterCounter("seats", ApplicationMetricLabel{"mode", "farm"}); err == nil {
		t.Fatal("series accepted a different label-key set")
	}
	for _, invalid := range [][]ApplicationMetricLabel{
		{{"le", "one"}}, {{"mode", "127.0.0.1"}}, {{"mode", "invalid\"name"}},
		{{"mode", "farm"}, {"mode", "expedition"}},
		{{"a", "a"}, {"b", "b"}, {"c", "c"}, {"d", "d"}, {"e", "e"}},
	} {
		if _, err := registry.RegisterGauge("invalid", invalid...); err == nil {
			t.Fatalf("invalid label set %v was accepted", invalid)
		}
	}
	histogram, err := registry.RegisterDurationHistogram("wait", []time.Duration{time.Second}, ApplicationMetricLabel{"mode", "farm"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.RegisterDurationHistogram("wait", []time.Duration{2 * time.Second}, ApplicationMetricLabel{"mode", "expedition"}); err == nil {
		t.Fatal("series accepted different histogram bounds")
	}
	farm.Add(2)
	expedition.Add(7)
	histogram.Observe(500 * time.Millisecond)
	var data strings.Builder
	registry.writePrometheus(&data)
	got := data.String()
	if strings.Count(got, "# TYPE astra_app_seats_total counter\n") != 1 || strings.Contains(got, "changed") {
		t.Fatalf("unstable metric family:\n%s", got)
	}
	for _, want := range []string{
		"astra_app_seats_total{mode=\"farm\",operation=\"join\"} 2\n",
		"astra_app_seats_total{mode=\"forest-chamber\",operation=\"join\"} 7\n",
		"astra_app_wait_seconds_bucket{mode=\"farm\",le=\"1\"} 1\n",
		"astra_app_wait_seconds_sum{mode=\"farm\"} 0.5\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q from\n%s", want, got)
		}
	}
}

func TestApplicationMetricsCapsRegisteredSeries(t *testing.T) {
	var registry ApplicationMetrics
	for i := range maxApplicationSeries {
		if _, err := registry.RegisterCounter("work", ApplicationMetricLabel{"outcome", fmt.Sprintf("result_%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.RegisterGauge("capacity"); err == nil {
		t.Fatal("a new metric exceeded the total series cap")
	}
	var data strings.Builder
	registry.writePrometheus(&data)
	if actual := strings.Count(data.String(), "astra_app_work_total{"); actual != maxApplicationSeries {
		t.Fatalf("expected %d samples, got %d", maxApplicationSeries, actual)
	}
}
