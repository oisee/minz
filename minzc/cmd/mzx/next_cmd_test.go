package main

import "testing"

func TestIsNextModel(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--model", "next", "--run", "a@1"}, true},
		{[]string{"--model=next"}, true},
		{[]string{"-model", "next"}, true},
		{[]string{"--model", "pentagon"}, false},
		{[]string{"--run", "next"}, false},
	} {
		if got := isNextModel(c.args); got != c.want {
			t.Errorf("%v: %v", c.args, got)
		}
	}
}
