package testsupport

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestBombPNGDeclaresBombDimensions(t *testing.T) {
	bomb := BombPNG(t)
	if w := binary.BigEndian.Uint32(bomb[16:20]); w != 8_000 {
		t.Fatalf("IHDR width = %d, want 8000", w)
	}
	if h := binary.BigEndian.Uint32(bomb[20:24]); h != 8_000 {
		t.Fatalf("IHDR height = %d, want 8000", h)
	}
}

func TestStreamPNGDecodesToTheDeclaredModel(t *testing.T) {
	cases := []struct {
		colorType, depth byte
		interlaced       bool
		want             color.Model
	}{
		{PNGGray, 8, false, color.GrayModel},
		{PNGGray, 16, false, color.Gray16Model},
		{PNGRGB, 8, false, color.RGBAModel},
		{PNGRGB, 16, true, color.RGBA64Model},
		{PNGRGBA, 8, true, color.NRGBAModel},
		{PNGGrayAlpha, 16, false, color.NRGBA64Model},
	}
	for _, tc := range cases {
		data := StreamPNG(t, 37, 23, tc.colorType, tc.depth, tc.interlaced)
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("type %d/%d interlaced=%v: %v", tc.colorType, tc.depth, tc.interlaced, err)
		}
		if img.ColorModel() != tc.want || img.Bounds().Dx() != 37 || img.Bounds().Dy() != 23 {
			t.Fatalf("type %d/%d: got %T %v", tc.colorType, tc.depth, img, img.Bounds())
		}
	}
	pal, err := png.Decode(bytes.NewReader(StreamPNG(t, 9, 9, PNGPaletted, 8, false)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pal.(*image.Paletted); !ok {
		t.Fatalf("paletted stream decoded to %T", pal)
	}
}
