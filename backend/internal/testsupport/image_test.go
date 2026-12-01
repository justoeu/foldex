package testsupport

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"

	_ "golang.org/x/image/webp"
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

func TestStreamPNGTransparentDecodesToNonPremultipliedAlpha(t *testing.T) {
	cases := []struct {
		colorType, depth byte
		header, decoded  color.Model
	}{
		{PNGGray, 8, color.GrayModel, color.NRGBAModel},
		{PNGGray, 16, color.Gray16Model, color.NRGBA64Model},
		{PNGRGB, 8, color.RGBAModel, color.NRGBAModel},
		{PNGRGB, 16, color.RGBA64Model, color.NRGBA64Model},
	}
	for _, tc := range cases {
		data := StreamPNGTransparent(t, 37, 23, tc.colorType, tc.depth, false)
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		// The gap the fixture exists to reproduce: the header says one model,
		// the decoder returns another.
		if cfg.ColorModel != tc.header || img.ColorModel() != tc.decoded {
			t.Fatalf("type %d/%d: header %v, decoded %T", tc.colorType, tc.depth, cfg.ColorModel, img)
		}
	}
}

func TestStreamWebPLosslessDecodes(t *testing.T) {
	for _, tc := range []struct {
		vp8x    bool
		palette int
		header  color.Model
	}{
		{false, 0, color.NRGBAModel},
		{true, 0, color.YCbCrModel},
		{false, 16, color.NRGBAModel},
		{true, 2, color.YCbCrModel},
	} {
		data := StreamWebPLossless(t, 37, 23, tc.vp8x, tc.palette)
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("vp8x=%v palette=%d: %v", tc.vp8x, tc.palette, err)
		}
		if format != "webp" || cfg.ColorModel != tc.header || cfg.Width != 37 || cfg.Height != 23 {
			t.Fatalf("vp8x=%v palette=%d: header %s %v %dx%d", tc.vp8x, tc.palette, format, cfg.ColorModel, cfg.Width, cfg.Height)
		}
		if _, ok := img.(*image.NRGBA); !ok || img.Bounds().Dx() != 37 || img.Bounds().Dy() != 23 {
			t.Fatalf("vp8x=%v palette=%d: decoded %T %v", tc.vp8x, tc.palette, img, img.Bounds())
		}
	}
}

func TestStreamWebPLosslessGroupsDecodes(t *testing.T) {
	for _, tc := range []struct {
		w, h, groups, cache int
		vp8x                bool
	}{
		{37, 23, 1, 0, false},
		{37, 23, 59, 3, true},
		{64, 64, 256, 11, false},
		{8, 8, 2600, 0, false}, // 4 tiles: the decoder's remap path
	} {
		data := StreamWebPLosslessGroups(t, tc.w, tc.h, tc.groups, tc.cache, tc.vp8x)
		if a, b := StreamWebPLosslessGroups(t, tc.w, tc.h, tc.groups, tc.cache, tc.vp8x), data; !bytes.Equal(a, b) {
			t.Fatalf("%+v: not deterministic", tc)
		}
		img, format, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		if _, ok := img.(*image.NRGBA); !ok || format != "webp" || img.Bounds().Dx() != tc.w || img.Bounds().Dy() != tc.h {
			t.Fatalf("%+v: decoded %s %T %v", tc, format, img, img.Bounds())
		}
	}
}

func TestStreamWebPAlphaGroupsDecodesTheAlphaThenFails(t *testing.T) {
	data := StreamWebPAlphaGroups(t, 40, 30, 70, 11)
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.ColorModel != color.NYCbCrAModel || cfg.Width != 40 || cfg.Height != 30 {
		t.Fatalf("header: %v %v", cfg, err)
	}
	// No image chunk follows the ALPH chunk: the decode fails at the end of
	// the chunk list ("invalid format"), not inside the alpha bitstream.
	if _, _, err := image.Decode(bytes.NewReader(data)); err == nil || err.Error() != "webp: invalid format" {
		t.Fatalf("decode: %v", err)
	}
	cut := data[:len(data)-40] // the ALPH bitstream cut short fails inside it
	if _, _, err := image.Decode(bytes.NewReader(cut)); err == nil || err.Error() == "webp: invalid format" {
		t.Fatalf("truncated decode: %v", err)
	}
}
