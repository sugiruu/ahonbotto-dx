package main

import (
	"strings"
	"testing"
	"testing/iotest"
)

func TestNext(t *testing.T) {
	const tags = "v1.9.99\nv1.10.9\nv1.10.10\nv1.2.3\nv2.0.0-rc.1\nv3.0.0+build\nv4.0.01\n"
	const invalid = "v01.2.3\nv1.02.3\n1.2.3\nv1.2\nv1.2.3.4\nV2.3.4\nv2.0.0-beta\n"
	for _, tc := range []struct{ tags, bump, want string }{
		{"", "patch", "v1.0.0"},
		{"", "minor", "v1.0.0"},
		{invalid, "major", "v1.0.0"},
		{"v0.0.0\nv0.99.99", "patch", "v1.0.0"},
		{tags, "patch", "v1.10.11"},
		{tags, "minor", "v1.11.0"},
		{tags, "major", "v2.0.0"},
		{"v9.99.99\nv10.0.1", "patch", "v10.0.2"},
		{"v18446744073709551615.0.0", "major", "v18446744073709551616.0.0"},
	} {
		got, err := next(strings.NewReader(tc.tags), tc.bump)
		if err != nil || got != tc.want {
			t.Errorf("next(%q, %q) = %q, %v, want %q", tc.tags, tc.bump, got, err, tc.want)
		}
	}
}

func TestRejectInvalidInput(t *testing.T) {
	if _, err := next(strings.NewReader(""), "other"); err == nil {
		t.Error("accepted invalid bump for first release")
	}
	if _, err := next(iotest.ErrReader(iotest.ErrTimeout), "minor"); err == nil {
		t.Error("ignored tag read failure")
	}
	if _, err := next(strings.NewReader("v1.0."+strings.Repeat("9", 123)), "patch"); err == nil {
		t.Error("accepted a version longer than the updater allows")
	}
}
