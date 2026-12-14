package ui

import (
	icolor "image/color"
	"strings"
	"testing"
)

func TestCanvasClearsPreviousFrame(t *testing.T) {
	for i := 0; i < 10; i++ {
		RenderCanvas("secret\nsecond", 12, 3, icolor.Black)
		frame := RenderCanvas("x", 12, 3, icolor.White)
		if strings.Contains(frame, "ecret") || strings.Contains(frame, "second") || !strings.Contains(frame, "x") {
			t.Fatalf("unexpected frame %q", frame)
		}
	}
}
