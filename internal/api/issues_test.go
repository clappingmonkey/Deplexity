package api

import "testing"

func TestDisplayTextHidesTerminalControls(t *testing.T) {
	got := DisplayText("a\x1b[2K\rb\u009bc\u202ed\xff")
	if got != "a\uFFFD[2K\uFFFDb\uFFFDc\uFFFDd\uFFFD" {
		t.Errorf("DisplayText = %q", got)
	}
}
