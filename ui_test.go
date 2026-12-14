package main

import (
	"testing"
	"time"
)

func TestFmtCount(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.0k"},
		{12345, "12.3k"},
		{999999, "1000.0k"},
		{1000000, "1.0M"},
		{1234567, "1.2M"},
	} {
		if got := fmtCount(c.n); got != c.want {
			t.Errorf("fmtCount(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestFooterLine(t *testing.T) {
	for _, c := range []struct {
		name  string
		tot   usage
		steps int
		d     time.Duration
		want  string
	}{
		{
			name:  "full",
			tot:   usage{prompt: 12345, completion: 450, cached: 9100, cost: 0.0012},
			steps: 3,
			d:     8200 * time.Millisecond,
			want:  "\x1b[2m[3 steps · 12.3k in (9.1k cached) · 450 out · $0.0012 · 8.2s]\x1b[0m",
		},
		{
			name:  "no cached, no cost, one step",
			tot:   usage{prompt: 999, completion: 5},
			steps: 1,
			d:     time.Second,
			want:  "\x1b[2m[1 step · 999 in · 5 out · 1.0s]\x1b[0m",
		},
		{
			name:  "big context",
			tot:   usage{prompt: 1234567, completion: 1000, cached: 1000000},
			steps: 12,
			d:     61 * time.Second,
			want:  "\x1b[2m[12 steps · 1.2M in (1.0M cached) · 1.0k out · 61.0s]\x1b[0m",
		},
	} {
		if got := footerLine(c.tot, c.steps, c.d); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
