package backend

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxApplicationMetrics   = 64
	maxApplicationSeries    = 128
	maxApplicationLabels    = 4
	maxApplicationBuckets   = 16
	applicationMetricPrefix = "astra_app_"
)

// ApplicationMetrics holds the metrics registered by trusted game modules
// during startup. Its zero value is ready for registration. A successful API
// construction seals the registry. Instruments can then record concurrently.
type ApplicationMetrics struct {
	mu          sync.Mutex
	sealed      bool
	families    map[string]*applicationMetricFamily
	names       map[string]struct{}
	seriesCount int
}

// ApplicationMetricLabel describes a fixed game dimension declared at startup.
// Use a stable enum such as a mode or outcome. Recording cannot add labels.
type ApplicationMetricLabel struct {
	Key, Value string
}

type applicationMetricFamily struct {
	kind      string
	labelKeys []string
	bounds    []time.Duration
	series    map[string]applicationMetric
}

type applicationMetric interface {
	writePrometheus(w io.Writer, name, labels string)
}

// RegisterCounter adds a monotonically increasing series with a _total suffix.
func (m *ApplicationMetrics) RegisterCounter(name string, labels ...ApplicationMetricLabel) (*ApplicationCounter, error) {
	counter := &ApplicationCounter{}
	if err := m.register(name, "counter", counter, nil, labels); err != nil {
		return nil, err
	}
	return counter, nil
}

// RegisterGauge adds a series for a current numeric reading.
func (m *ApplicationMetrics) RegisterGauge(name string, labels ...ApplicationMetricLabel) (*ApplicationGauge, error) {
	gauge := &ApplicationGauge{}
	if err := m.register(name, "gauge", gauge, nil, labels); err != nil {
		return nil, err
	}
	return gauge, nil
}

// RegisterDurationHistogram adds a _seconds histogram series with fixed,
// positive, strictly increasing duration bounds and an implicit +Inf bucket.
func (m *ApplicationMetrics) RegisterDurationHistogram(name string, bounds []time.Duration, labels ...ApplicationMetricLabel) (*ApplicationDurationHistogram, error) {
	if len(bounds) == 0 || len(bounds) > maxApplicationBuckets {
		return nil, errors.New("application histogram requires 1 to 16 duration bounds")
	}
	var previous time.Duration
	for _, bound := range bounds {
		if bound <= previous {
			return nil, errors.New("application histogram bounds must be positive and strictly increasing")
		}
		previous = bound
	}
	histogram := &ApplicationDurationHistogram{bounds: slices.Clone(bounds), bins: make([]uint64, len(bounds))}
	if err := m.register(name, "histogram", histogram, histogram.bounds, labels); err != nil {
		return nil, err
	}
	return histogram, nil
}

func (m *ApplicationMetrics) register(name, kind string, metric applicationMetric, bounds []time.Duration, labels []ApplicationMetricLabel) error {
	if !validApplicationMetricName(name, 64) {
		return errors.New("application metric name must be 1 to 64 lowercase letters, digits, or underscores and start with a letter")
	}
	labelKeys, labelText, err := prepareApplicationMetricLabels(labels)
	if err != nil {
		return err
	}
	base := applicationMetricPrefix + name
	exported := base
	var names []string
	switch kind {
	case "counter":
		exported += "_total"
		names = []string{base, exported}
	case "histogram":
		exported += "_seconds"
		names = []string{base, exported, exported + "_bucket", exported + "_sum", exported + "_count"}
	default:
		names = []string{base}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.sealed:
		return errors.New("application metrics are already attached to an API")
	case m.seriesCount == maxApplicationSeries:
		return errors.New("application metric series limit reached")
	}
	family := m.families[exported]
	if family == nil {
		if len(m.families) == maxApplicationMetrics {
			return errors.New("application metric family limit reached")
		}
		for _, reserved := range names {
			if _, exists := m.names[reserved]; exists {
				return fmt.Errorf("duplicate application metric %q", reserved)
			}
		}
		if m.families == nil {
			m.families = make(map[string]*applicationMetricFamily)
			m.names = make(map[string]struct{})
		}
		for _, reserved := range names {
			m.names[reserved] = struct{}{}
		}
		family = &applicationMetricFamily{kind: kind, labelKeys: labelKeys, bounds: bounds, series: make(map[string]applicationMetric)}
		m.families[exported] = family
	} else if family.kind != kind || !slices.Equal(family.labelKeys, labelKeys) || !slices.Equal(family.bounds, bounds) {
		return fmt.Errorf("conflicting application metric definition %q", exported)
	}
	if _, exists := family.series[labelText]; exists {
		return fmt.Errorf("duplicate application metric series %q", exported)
	}
	family.series[labelText] = metric
	m.seriesCount++
	return nil
}

func validApplicationMetricName(name string, maximum int) bool {
	if len(name) == 0 || len(name) > maximum || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func prepareApplicationMetricLabels(labels []ApplicationMetricLabel) ([]string, string, error) {
	if len(labels) == 0 {
		return nil, "", nil
	}
	if len(labels) > maxApplicationLabels {
		return nil, "", errors.New("application metrics allow at most four labels per series")
	}
	labels = slices.Clone(labels)
	slices.SortFunc(labels, func(left, right ApplicationMetricLabel) int { return cmp.Compare(left.Key, right.Key) })
	keys := make([]string, 0, len(labels))
	var text strings.Builder
	text.WriteByte('{')
	for i, label := range labels {
		if !validApplicationMetricName(label.Key, 32) || label.Key == "le" || !validApplicationMetricLabelValue(label.Value) {
			return nil, "", errors.New("invalid application metric label")
		}
		if i > 0 {
			if labels[i-1].Key == label.Key {
				return nil, "", errors.New("duplicate application metric label key")
			}
			text.WriteByte(',')
		}
		keys = append(keys, label.Key)
		text.WriteString(label.Key + "=" + strconv.Quote(label.Value))
	}
	text.WriteByte('}')
	return keys, text.String(), nil
}

func validApplicationMetricLabelValue(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func (m *ApplicationMetrics) seal() {
	m.mu.Lock()
	m.sealed = true
	m.mu.Unlock()
}

func (m *ApplicationMetrics) writePrometheus(w io.Writer) {
	type series struct {
		labels string
		metric applicationMetric
	}
	type familySnapshot struct {
		name, kind string
		series     []series
	}
	m.mu.Lock()
	snapshot := make([]familySnapshot, 0, len(m.families))
	for _, name := range slices.Sorted(maps.Keys(m.families)) {
		family := m.families[name]
		values := make([]series, 0, len(family.series))
		for _, labels := range slices.Sorted(maps.Keys(family.series)) {
			values = append(values, series{labels, family.series[labels]})
		}
		snapshot = append(snapshot, familySnapshot{name, family.kind, values})
	}
	m.mu.Unlock()
	for _, family := range snapshot {
		fmt.Fprintf(w, "# TYPE %s %s\n", family.name, family.kind)
		for _, sample := range family.series {
			sample.metric.writePrometheus(w, family.name, sample.labels)
		}
	}
}

// ApplicationCounter is a handle to one predeclared counter series.
type ApplicationCounter struct {
	value atomic.Uint64
}

// Add increases the counter. A saturated counter remains at the largest value.
func (c *ApplicationCounter) Add(delta uint64) {
	for {
		current := c.value.Load()
		next := current + min(delta, math.MaxUint64-current)
		if next == current || c.value.CompareAndSwap(current, next) {
			return
		}
	}
}

func (c *ApplicationCounter) writePrometheus(w io.Writer, name, labels string) {
	fmt.Fprintf(w, "%s%s %d\n", name, labels, c.value.Load())
}

// ApplicationGauge is a handle to one predeclared gauge series.
type ApplicationGauge struct {
	bits atomic.Uint64
}

// Set records a finite value and reports whether it was accepted.
func (g *ApplicationGauge) Set(value float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return false
	}
	g.bits.Store(math.Float64bits(value))
	return true
}

func (g *ApplicationGauge) writePrometheus(w io.Writer, name, labels string) {
	fmt.Fprintf(w, "%s%s %g\n", name, labels, math.Float64frombits(g.bits.Load()))
}

// ApplicationDurationHistogram is a handle to one predeclared duration series.
type ApplicationDurationHistogram struct {
	bounds     []time.Duration
	mu         sync.Mutex
	bins       []uint64
	count      uint64
	sumSeconds float64
}

// Observe adds a nonnegative duration and reports whether it was accepted.
func (h *ApplicationDurationHistogram) Observe(duration time.Duration) bool {
	if duration < 0 {
		return false
	}
	i, _ := slices.BinarySearch(h.bounds, duration)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.count == math.MaxUint64 {
		return false
	}
	if i < len(h.bins) {
		h.bins[i]++
	}
	h.count++
	h.sumSeconds += duration.Seconds()
	return true
}

func (h *ApplicationDurationHistogram) writePrometheus(w io.Writer, name, labels string) {
	h.mu.Lock()
	bins, count, sum := slices.Clone(h.bins), h.count, h.sumSeconds
	h.mu.Unlock()
	prefix := "{"
	if labels != "" {
		prefix = labels[:len(labels)-1] + ","
	}
	var bucket uint64
	for i, bound := range h.bounds {
		bucket += bins[i]
		seconds := strconv.FormatFloat(bound.Seconds(), 'f', -1, 64)
		fmt.Fprintf(w, "%s_bucket%sle=%q} %d\n", name, prefix, seconds, bucket)
	}
	fmt.Fprintf(w, "%s_bucket%sle=\"+Inf\"} %d\n%s_sum%s %g\n%s_count%s %d\n",
		name, prefix, count, name, labels, sum, name, labels, count)
}
