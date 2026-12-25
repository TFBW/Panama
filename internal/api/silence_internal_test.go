package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/TFBW/Panama/internal/catalogue"
)

// Whoever asks who is affected must hear about everybody, and not one page.
func TestEverything(t *testing.T) {
	for _, n := range []int{0, 1, maxLimit - 1, maxLimit, maxLimit + 1, 2*maxLimit + 5} {
		var names []string
		for i := range n {
			names = append(names, fmt.Sprintf("%05d", i))
		}
		fetch := func(_ context.Context, p catalogue.Page) (out []string, _ error) {
			for _, x := range names {
				if x > p.After && len(out) < p.Limit {
					out = append(out, x)
				}
			}
			return out, nil
		}
		got, err := everything(context.Background(), fetch, func(s string) string { return s }, func(s string) any { return s })
		if err != nil || len(got) != n || n > 0 && got[n-1] != names[n-1] {
			t.Errorf("%d of %d, %v", len(got), n, err)
		}
	}
}
