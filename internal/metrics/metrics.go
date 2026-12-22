// Package metrics is a minimal Prometheus text exporter.
package metrics

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
)

// Counter is a counter with an optional, preformatted label set such as `app="demo"`.
type Counter struct {
	name string
	mu   sync.Mutex
	vals map[string]uint64
}

type gauge struct {
	name string
	fn   func() float64
}

// Registry holds metrics in registration order. Register everything before serving.
type Registry struct {
	counters []*Counter
	gauges   []gauge
}

func (r *Registry) Counter(name string) *Counter {
	c := &Counter{name: name, vals: map[string]uint64{}}
	r.counters = append(r.counters, c)
	return c
}

func (r *Registry) Gauge(name string, fn func() float64) {
	r.gauges = append(r.gauges, gauge{name, fn})
}

func (c *Counter) Add(labels string, n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	c.vals[labels] += uint64(n)
	c.mu.Unlock()
}

func (c *Counter) Get(labels string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vals[labels]
}

func (r *Registry) Write(w io.Writer) {
	for _, c := range r.counters {
		fmt.Fprintf(w, "# TYPE %s counter\n", c.name)
		c.mu.Lock()
		vals := maps.Clone(c.vals)
		c.mu.Unlock()
		for _, l := range slices.Sorted(maps.Keys(vals)) {
			if l == "" {
				fmt.Fprintf(w, "%s %d\n", c.name, vals[l])
			} else {
				fmt.Fprintf(w, "%s{%s} %d\n", c.name, l, vals[l])
			}
		}
	}
	for _, g := range r.gauges {
		fmt.Fprintf(w, "# TYPE %s gauge\n%s %g\n", g.name, g.name, g.fn())
	}
}
