// Package metrics describes the server to monitoring systems, in the
// OpenMetrics text format.
package metrics

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ContentType is that of what Write produces.
const ContentType = "application/openmetrics-text; version=1.0.0; charset=utf-8"

// Family is a metric with all its values.
type Family struct {
	Name    string // without the _total of a counter
	Type    string // "counter", "gauge" or "histogram"
	Help    string
	Labels  []string
	Samples []Sample
}

// Sample is one value.
type Sample struct {
	Suffix string   // such as "_total"
	Values []string // of the labels, in the same order
	Bucket string   // the label le, for the buckets of a histogram
	Value  float64
}

var escape = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)

// Write writes some metrics.
func Write(w io.Writer, families []Family) error {
	b := bufio.NewWriter(w)
	for _, f := range families {
		if len(f.Samples) == 0 {
			continue
		}
		fmt.Fprintf(b, "# TYPE %s %s\n# HELP %s %s\n", f.Name, f.Type, f.Name, escape.Replace(f.Help))
		for _, s := range f.Samples {
			b.WriteString(f.Name + s.Suffix)
			var labels []string
			for i, l := range f.Labels {
				labels = append(labels, l+`="`+escape.Replace(s.Values[i])+`"`)
			}
			if s.Bucket != "" {
				labels = append(labels, `le="`+s.Bucket+`"`)
			}
			if len(labels) > 0 {
				b.WriteString("{" + strings.Join(labels, ",") + "}")
			}
			b.WriteString(" " + strconv.FormatFloat(s.Value, 'f', -1, 64) + "\n")
		}
	}
	b.WriteString("# EOF\n")
	return b.Flush()
}

const separator = "\x00" // cannot be in a label's value

// Counter counts, starting from when the server did.
type Counter struct {
	family Family
	mu     sync.Mutex
	values map[string]float64
}

func newCounter(name, help string, labels ...string) *Counter {
	return &Counter{family: Family{Name: name, Type: "counter", Help: help, Labels: labels}, values: map[string]float64{}}
}

// Add adds to the counter for some values of its labels.
func (c *Counter) Add(n float64, values ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[strings.Join(values, separator)] += n
}

// Family returns the counter's values. If group is not empty, it leaves out
// those of other groups, which must be the first label.
func (c *Counter) Family(group string) Family {
	c.mu.Lock()
	defer c.mu.Unlock()
	f := c.family
	for _, k := range slices.Sorted(maps.Keys(c.values)) {
		values := strings.Split(k, separator)
		if group == "" || values[0] == group {
			if len(f.Labels) == 0 {
				values = nil
			}
			f.Samples = append(f.Samples, Sample{Suffix: "_total", Values: values, Value: c.values[k]})
		}
	}
	return f
}

// buckets are the upper limits of a histogram's, in seconds. Requests last from
// a millisecond to hours, for a large file on a slow network.
var buckets = []float64{0.01, 0.1, 1, 10, 100, 1000}

// Histogram counts how long things take.
type Histogram struct {
	family Family
	mu     sync.Mutex
	values map[string][]float64 // the count of each bucket, then of all, then the sum
}

func newHistogram(name, help string, labels ...string) *Histogram {
	return &Histogram{family: Family{Name: name, Type: "histogram", Help: help, Labels: labels}, values: map[string][]float64{}}
}

// Observe adds one thing that took some time.
func (h *Histogram) Observe(d time.Duration, values ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := strings.Join(values, separator)
	v := h.values[k]
	if v == nil {
		v = make([]float64, len(buckets)+2)
		h.values[k] = v
	}
	for i, limit := range buckets {
		if d.Seconds() <= limit {
			v[i]++
		}
	}
	v[len(buckets)]++
	v[len(buckets)+1] += d.Seconds()
}

// Family returns the histogram's values.
func (h *Histogram) Family() Family {
	h.mu.Lock()
	defer h.mu.Unlock()
	f := h.family
	for _, k := range slices.Sorted(maps.Keys(h.values)) {
		values, v := strings.Split(k, separator), h.values[k]
		for i, limit := range buckets {
			le := strconv.FormatFloat(limit, 'f', -1, 64)
			if !strings.Contains(le, ".") {
				le += ".0" // as the format requires
			}
			f.Samples = append(f.Samples, Sample{Suffix: "_bucket", Values: values, Bucket: le, Value: v[i]})
		}
		all := v[len(buckets)]
		f.Samples = append(f.Samples,
			Sample{Suffix: "_bucket", Values: values, Bucket: "+Inf", Value: all},
			Sample{Suffix: "_count", Values: values, Value: all},
			Sample{Suffix: "_sum", Values: values, Value: v[len(buckets)+1]})
	}
	return f
}
