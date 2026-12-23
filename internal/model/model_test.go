package model

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckName(t *testing.T) {
	good := []string{"a", "_x", "0", "frob-2026.12.24.log", "A~b_c-d.e", strings.Repeat("x", 200)}
	bad := []string{"", ".", "..", ".hidden", "-rf", "~", "~me", "a/b", "a b", "a\n", "é", "a:b", "a%20b", strings.Repeat("x", 201)}
	for _, s := range good {
		if err := CheckName(s); err != nil {
			t.Errorf("CheckName(%q) = %v, want nil", s, err)
		}
	}
	for _, s := range bad {
		if err := CheckName(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("CheckName(%q) = %v, want ErrInvalid", s, err)
		}
	}
}

func TestParseFingerprint(t *testing.T) {
	const h = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	for _, s := range []string{"sha256-" + h + "-0", "sha256-" + h + "-9223372036854775807"} {
		f, err := ParseFingerprint(s)
		if err != nil || f.String() != s {
			t.Errorf("ParseFingerprint(%q) = %v, %v", s, f, err)
		}
	}
	for _, s := range []string{
		"", h, "sha256-" + h, "sha256-" + h + "-", "sha256-" + h + "--1", "sha256-" + h + "-+1",
		"sha256-" + h + "-01", "sha256-" + h + "-1 ", "sha256-" + h + "-9223372036854775808",
		"sha256-" + strings.ToUpper(h) + "-1", "sha256-" + h[1:] + "-1", "sha256-" + h[1:] + "g-1",
		"SHA256-" + h + "-1", "sha1-" + h[:40] + "-1", "md5-" + h[:32] + "-1", "sha256-../../../etc/passwd-1",
	} {
		if _, err := ParseFingerprint(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseFingerprint(%q) = %v, want ErrInvalid", s, err)
		}
	}
}

func TestParseAccountRef(t *testing.T) {
	if r, err := ParseAccountRef("isp-ops/site1"); err != nil || r != (AccountRef{"isp-ops", "site1"}) {
		t.Errorf("got %v, %v", r, err)
	}
	for _, s := range []string{"", "x", "/x", "x/", "a/b/c", "~/x"} {
		if _, err := ParseAccountRef(s); !errors.Is(err, ErrInvalid) {
			t.Errorf("ParseAccountRef(%q) = %v, want ErrInvalid", s, err)
		}
	}
}
