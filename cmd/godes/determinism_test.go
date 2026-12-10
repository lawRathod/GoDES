package main

import "testing"

func TestParseDetSeeds(t *testing.T) {
	cases := []struct {
		in   string
		want []int64
		bad  bool
	}{
		{in: "", want: []int64{1}},
		{in: "1", want: []int64{1}},
		{in: "1,2,3", want: []int64{1, 2, 3}},
		{in: " 7 , 42 ", want: []int64{7, 42}},
		{in: "1,1", bad: true},
		{in: "x", bad: true},
		{in: "1,,2", bad: true},
	}
	for _, c := range cases {
		got, err := parseDetSeeds(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("parseDetSeeds(%q) = %v, want an error", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseDetSeeds(%q): %v", c.in, err)
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("parseDetSeeds(%q) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("parseDetSeeds(%q) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}
