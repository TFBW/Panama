package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestWrite(t *testing.T) {
	c := newCounter("c", "Counts \"things\"\nand \\.", "group", "x")
	c.Add(1, "b", "y")
	c.Add(2, "a", `quote " backslash \ newline`+"\n")
	c.Add(0.5, "b", "y")
	h := newHistogram("h_seconds", "Time.", "op")
	h.Observe(10*time.Millisecond, "GET")
	h.Observe(2*time.Second, "GET")
	h.Observe(time.Hour, "GET")
	big := Family{Name: "g_bytes", Type: "gauge", Help: "Big.", Samples: []Sample{{Value: 1e15 + 1}}}
	var b strings.Builder
	if err := Write(&b, []Family{c.Family(""), h.Family(), newCounter("none", "Nothing.").Family(""), big, c.Family("a")}); err != nil {
		t.Fatal(err)
	}
	want := `# TYPE c counter
# HELP c Counts \"things\"\nand \\.
c_total{group="a",x="quote \" backslash \\ newline\n"} 2
c_total{group="b",x="y"} 1.5
# TYPE h_seconds histogram
# HELP h_seconds Time.
h_seconds_bucket{op="GET",le="0.01"} 1
h_seconds_bucket{op="GET",le="0.1"} 1
h_seconds_bucket{op="GET",le="1.0"} 1
h_seconds_bucket{op="GET",le="10.0"} 2
h_seconds_bucket{op="GET",le="100.0"} 2
h_seconds_bucket{op="GET",le="1000.0"} 2
h_seconds_bucket{op="GET",le="+Inf"} 3
h_seconds_count{op="GET"} 3
h_seconds_sum{op="GET"} 3602.01
# TYPE g_bytes gauge
# HELP g_bytes Big.
g_bytes 1000000000000001
# TYPE c counter
# HELP c Counts \"things\"\nand \\.
c_total{group="a",x="quote \" backslash \\ newline\n"} 2
# EOF
`
	if got := b.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
