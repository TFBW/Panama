package api

import (
	"net/netip"
	"sync"
	"time"
)

// Guessing passwords is slowed down for each account from each address, and for
// each address in all. It is not slowed down for an account from everywhere,
// because then anybody could keep an administrator out.
const (
	freeTries    = 5  // for an account from an address
	freeAddress  = 30 // for an address
	longestWait  = 15 * time.Minute
	triesForget  = time.Hour
	mostWatched  = 10_000
	shortestWait = 30 * time.Second
)

type tries struct {
	failed int
	last   time.Time
	until  time.Time // when to allow another
}

// throttle holds this in memory only. Restarting the server forgets it.
type throttle struct {
	mu sync.Mutex
	m  map[string]*tries
}

// place is what counts as one address. A network with IPv6 has a great many, so
// all in the same /64 count as one.
func place(remote string) string {
	a, err := netip.ParseAddrPort(remote)
	if err != nil {
		return remote
	}
	ip := a.Addr().Unmap().WithZone("")
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}

// begin returns how long to wait, or zero if a try may go ahead. That counts as
// a failure until succeed says otherwise, so that many at once gain nothing.
func (t *throttle) begin(now time.Time, account, address string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil || len(t.m) >= mostWatched {
		t.forget(now)
	}
	wait := time.Duration(0)
	for _, k := range []string{address, address + " " + account} {
		if x := t.m[k]; x != nil {
			wait = max(wait, x.until.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	for k, free := range map[string]int{address: freeAddress, address + " " + account: freeTries} {
		x := t.m[k]
		if x == nil || now.Sub(x.last) > triesForget {
			x = &tries{}
			t.m[k] = x
		}
		x.failed++
		x.last = now
		if over := x.failed - free; over >= 0 {
			x.until = now.Add(min(longestWait, shortestWait<<min(over, 10)))
		}
	}
	return 0
}

// succeed takes back what begin counted.
func (t *throttle) succeed(account, address string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, address+" "+account)
	if x := t.m[address]; x != nil {
		x.failed--
		x.until = time.Time{}
	}
}

func (t *throttle) forget(now time.Time) {
	kept := map[string]*tries{}
	for k, x := range t.m {
		// If there are still too many, what is not being held back can go too.
		if now.Sub(x.last) <= triesForget && (len(t.m) < mostWatched || x.until.After(now)) {
			kept[k] = x
		}
	}
	t.m = kept
}
