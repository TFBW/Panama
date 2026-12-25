package api

import (
	"fmt"
	"testing"
	"time"
)

func TestPlace(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.1:5": "10.0.0.1", "[::ffff:10.0.0.1]:5": "10.0.0.1", "[2001:db8:1:2:3:4:5:6]:7": "2001:db8:1:2::/64", "[fe80::1%eth0]:1": "fe80::/64", "odd": "odd",
	} {
		if got := place(in); got != want {
			t.Errorf("place(%s) = %s, want %s", in, got, want)
		}
	}
}

// Many addresses must not use up the memory, nor let those off that are being
// held back.
func TestThrottleForgets(t *testing.T) {
	var x throttle
	now := time.Now()
	for range freeTries {
		x.begin(now, "a", "bad")
	}
	for i := range 3 * mostWatched {
		x.begin(now, "a", fmt.Sprint(i))
	}
	if len(x.m) > mostWatched+2 {
		t.Errorf("%d are remembered", len(x.m))
	}
	if x.begin(now, "a", "bad") == 0 {
		t.Error("one that was held back was let off")
	}
	for wait, n := time.Duration(0), 0; wait < longestWait; n++ {
		if n > 20 {
			t.Fatal("the wait stops growing")
		}
		now = now.Add(wait)
		x.begin(now, "b", "bad2")
		wait = x.m["bad2 b"].until.Sub(now)
	}
}
