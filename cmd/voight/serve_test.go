package main

import (
	"bytes"
	"os"
	"testing"
)

func TestColorsOnlyOnATerminal(t *testing.T) {
	// A device of characters, as a terminal is.
	device, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	if !colors(device) || colors(file) || colors(&bytes.Buffer{}) {
		t.Error("a terminal has colors, and nothing else")
	}
	t.Setenv("TERM", "dumb")
	if colors(device) {
		t.Error("this terminal has no colors")
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "1")
	if colors(device) {
		t.Error("the owner wants no colors")
	}
}
