package api

import (
	"testing"

	"github.com/TFBW/Panama/internal/model"
)

func FuzzMakeFilename(f *testing.F) {
	for _, s := range []string{"a b.csv", "\x00a", "a\x00.b", "\xff", ".", "~-", "é.é", "a.\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		name := makeFilename(s)
		if err := model.CheckName(name); err != nil {
			t.Errorf("%q became %q: %v", s, name, err)
		}
		if again := makeFilename(name); again != name {
			t.Errorf("%q became %q, and then %q", s, name, again)
		}
	})
}
