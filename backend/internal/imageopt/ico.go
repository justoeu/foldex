package imageopt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"

	"golang.org/x/image/bmp"
)

// PNG inside an ICO entry is a complete file, not a DIB.
var pngSig = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

func sniffICO(data []byte) bool {
	if len(data) < 6 {
		return false
	}
	reserved := binary.LittleEndian.Uint16(data[0:2])
	kind := binary.LittleEndian.Uint16(data[2:4])
	return reserved == 0 && kind == 1
}

func exceedsPixelCap(w, h int) bool {
	// One side past the cap is enough: the product would overflow int64
	// before the comparison for a hostile uint32 dimension.
	if w > maxPixels || h > maxPixels {
		return true
	}
	return int64(w)*int64(h) > maxPixels
}

func firstICOPayload(data []byte) ([]byte, error) {
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	dirEnd := 6 + count*16
	if count == 0 || dirEnd > len(data) {
		return nil, fmt.Errorf("%w: truncated ico", ErrDecode)
	}
	var tooBig error
	for i := 0; i < count; i++ {
		ent := data[6+i*16 : 6+(i+1)*16]
		payload, ok := icoEntryPayload(data, ent)
		if !ok {
			continue
		}
		img, err := decodeICOEntry(payload)
		if err == nil {
			return img, nil
		}
		if errors.Is(err, ErrTooLarge) && tooBig == nil {
			tooBig = err
		}
	}
	if tooBig != nil {
		return nil, tooBig
	}
	return nil, fmt.Errorf("%w: ico has no decodable image", ErrDecode)
}

func icoEntryPayload(file, ent []byte) ([]byte, bool) {
	size := binary.LittleEndian.Uint32(ent[8:12])
	off := binary.LittleEndian.Uint32(ent[12:16])
	if size == 0 {
		return nil, false
	}
	end := uint64(off) + uint64(size)
	if uint64(off) > uint64(len(file)) || end > uint64(len(file)) {
		return nil, false
	}
	return file[off:end], true
}

func decodeICOEntry(payload []byte) ([]byte, error) {
	if bytes.HasPrefix(payload, pngSig) {
		return pngEntry(payload)
	}
	return dibEntry(payload)
}

func pngEntry(payload []byte) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	if exceedsPixelCap(cfg.Width, cfg.Height) {
		return nil, fmt.Errorf("%w: %dx%d", ErrTooLarge, cfg.Width, cfg.Height)
	}
	if _, _, err := image.Decode(bytes.NewReader(payload)); err != nil {
		return nil, err
	}
	return payload, nil
}

// dibEntry decodes a classic ICO bitmap. The DIB has no BITMAPFILEHEADER, and
// biHeight counts the XOR bitmap plus the AND mask, so the mask is not part of
// the image that gets re-encoded. Dimensions are checked before the framebuffer
// is allocated.
func dibEntry(dib []byte) ([]byte, error) {
	if len(dib) < 40 {
		return nil, errors.New("imageopt: short dib")
	}
	// Classic ICO bitmaps use BITMAPINFOHEADER. Newer icons are PNG entries.
	infoLen := binary.LittleEndian.Uint32(dib[0:4])
	if infoLen != 40 {
		return nil, errors.New("imageopt: unsupported dib header")
	}
	width := int32(binary.LittleEndian.Uint32(dib[4:8]))
	height := int32(binary.LittleEndian.Uint32(dib[8:12]))
	if width <= 0 || height <= 0 {
		return nil, errors.New("imageopt: bad dib dimensions")
	}
	// The AND mask occupies the second half of a classic ICO DIB.
	if height%2 == 0 {
		height /= 2
	}
	if exceedsPixelCap(int(width), int(height)) {
		return nil, fmt.Errorf("%w: %dx%d", ErrTooLarge, width, height)
	}
	planes := binary.LittleEndian.Uint16(dib[12:14])
	bpp := binary.LittleEndian.Uint16(dib[14:16])
	if planes != 1 || binary.LittleEndian.Uint32(dib[16:20]) != 0 {
		return nil, errors.New("imageopt: unsupported dib")
	}
	colors, row, err := dibLayout(dib, int(width), bpp)
	if err != nil {
		return nil, err
	}
	need := uint64(infoLen) + uint64(colors)*4 + uint64(row)*uint64(height)
	if need > uint64(len(dib)) {
		return nil, errors.New("imageopt: truncated dib")
	}
	patched := append([]byte(nil), dib...)
	binary.LittleEndian.PutUint32(patched[8:12], uint32(height))
	bmpBytes := withBMPFileHeader(patched, 14+infoLen+colors*4)
	img, err := bmp.Decode(bytes.NewReader(bmpBytes))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func dibLayout(dib []byte, width int, bpp uint16) (colors uint32, row int, err error) {
	switch bpp {
	case 1, 2, 4, 8:
		colors = binary.LittleEndian.Uint32(dib[32:36])
		if colors == 0 {
			colors = 1 << bpp
		}
		if colors > 1<<bpp {
			return 0, 0, errors.New("imageopt: bad dib palette")
		}
		ppb := 8 / int(bpp)
		raw := (width + ppb - 1) / ppb
		row = (raw + 3) &^ 3
	case 24:
		row = (3*width + 3) &^ 3
	case 32:
		row = width * 4
	default:
		return 0, 0, errors.New("imageopt: unsupported dib depth")
	}
	return colors, row, nil
}

func withBMPFileHeader(dib []byte, offBits uint32) []byte {
	out := make([]byte, 14+len(dib))
	out[0], out[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(out[2:6], uint32(len(out)))
	binary.LittleEndian.PutUint32(out[10:14], offBits)
	copy(out[14:], dib)
	return out
}
