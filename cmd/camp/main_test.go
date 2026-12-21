package main

import (
	"io"
	"strings"
	"testing"
)

func execute(args ...string) error {
	root := newRoot()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetArgs(args)
	return root.Execute()
}

func TestCLIValidatesArgs(t *testing.T) {
	cases := map[string][]string{
		"new without remote": {"new", "x"},
		"open without name":  {"open"},
		"push two names":     {"push", "a", "b"},
		"unknown command":    {"frobnicate", "x"},
		"serve with args":    {"_staging-serve", "extra"},
	}
	for name, args := range cases {
		if err := execute(args...); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestStagingServeIsHidden(t *testing.T) {
	root := newRoot()
	c, _, err := root.Find([]string{"_staging-serve"})
	if err != nil || !c.Hidden {
		t.Fatalf("staging command missing or visible: %v", err)
	}
	if strings.Contains(root.UsageString(), "_staging-serve") || strings.Contains(root.UsageString(), "_proxy-serve") {
		t.Fatal("staging command shown in help")
	}
}

func TestDoneFlagsRepeat(t *testing.T) {
	c := doneCmd()
	if err := c.ParseFlags([]string{"--discard-volume", "a", "--discard-volume", "b", "--discard-ignored"}); err != nil {
		t.Fatal(err)
	}
	vols, _ := c.Flags().GetStringArray("discard-volume")
	ign, _ := c.Flags().GetBool("discard-ignored")
	if len(vols) != 2 || !ign {
		t.Fatalf("got %v %v", vols, ign)
	}
}
