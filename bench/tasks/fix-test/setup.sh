#!/usr/bin/env bash
# A small statistics package whose Median is wrong for an even count.
source "$(dirname "$0")/../lib.sh"
cd "$1"
init
cat > go.mod <<'GO'
module example.com/stats

go 1.21
GO
cat > stats.go <<'GO'
// Package stats summarises lists of numbers.
package stats

import "sort"

// Mean is the average of xs, or 0 for none.
func Mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sum := 0.0
	for _, x := range xs {
		sum += x
	}
	return sum / float64(len(xs))
}

// Median is the middle value of xs, or the mean of the two middle values
// when there is an even number of them. xs is not changed.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	return s[n/2]
}

// Range is the largest value minus the smallest.
func Range(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	lo, hi := xs[0], xs[0]
	for _, x := range xs {
		if x < lo {
			lo = x
		}
		if x > hi {
			hi = x
		}
	}
	return hi - lo
}
GO
cat > stats_test.go <<'GO'
package stats

import "testing"

func TestMean(t *testing.T) {
	if got := Mean([]float64{1, 2, 3, 6}); got != 3 {
		t.Errorf("Mean = %v, want 3", got)
	}
}

func TestMedian(t *testing.T) {
	cases := []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{5}, 5},
		{[]float64{3, 1, 2}, 2},
		{[]float64{4, 1, 3, 2}, 2.5},
		{[]float64{10, 20}, 15},
	}
	for _, c := range cases {
		in := append([]float64(nil), c.in...)
		if got := Median(c.in); got != c.want {
			t.Errorf("Median(%v) = %v, want %v", in, got, c.want)
		}
		for i := range in {
			if in[i] != c.in[i] {
				t.Errorf("Median changed its input: %v", c.in)
			}
		}
	}
}

func TestRange(t *testing.T) {
	if got := Range([]float64{4, -1, 7}); got != 8 {
		t.Errorf("Range = %v, want 8", got)
	}
}
GO
commit "stats: mean, median, range"
