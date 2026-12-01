package imageopt

import (
	"bytes"
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/webp"

	"foldex/internal/testsupport"
)

// TestEstimate_LosslessWebPChargesItsHuffmanGroups is the regression for the
// lossless WebP gap: x/image/vp8l allocates a group of Huffman trees per meta
// prefix code, up to 2600 of them, and a group costs the stream a few dozen
// bytes. Charged by area, a 204×204 image declaring 2599 groups (a 590 KB file)
// was charged 5.2 MiB and allocated 156 MiB; 128×128 with 1000 groups, 4.5 MiB
// against 60 MiB — and the 256 MiB budget would have admitted dozens at once.
// Every case here must either be refused before it allocates or allocate no
// more than it was charged, across group counts, colour caches, both
// containers, and the ALPH chunk (decoded as VP8L before the image chunk).
func TestEstimate_LosslessWebPChargesItsHuffmanGroups(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"204x204 2599 groups cache 11 (the reported case)", testsupport.StreamWebPLosslessGroups(t, 204, 204, 2599, 11, false)},
		{"204x204 2599 groups no cache", testsupport.StreamWebPLosslessGroups(t, 204, 204, 2599, 0, false)},
		{"128x128 1000 groups cache 11", testsupport.StreamWebPLosslessGroups(t, 128, 128, 1000, 11, false)},
		{"128x128 1000 groups VP8X", testsupport.StreamWebPLosslessGroups(t, 128, 128, 1000, 11, true)},
		{"128x128 300 groups cache 4", testsupport.StreamWebPLosslessGroups(t, 128, 128, 300, 4, false)},
		{"64x64 64 groups cache 11", testsupport.StreamWebPLosslessGroups(t, 64, 64, 64, 11, false)},
		{"8x8 2600 groups, 4 tiles (parsed, mostly unreferenced)", testsupport.StreamWebPLosslessGroups(t, 8, 8, 2600, 11, false)},
		{"1000x1000 1 group (area dominates)", testsupport.StreamWebPLosslessGroups(t, 1000, 1000, 1, 0, false)},
		{"ALPH 204x204 2599 groups cache 11", testsupport.StreamWebPAlphaGroups(t, 204, 204, 2599, 11)},
		{"ALPH 128x128 1000 groups", testsupport.StreamWebPAlphaGroups(t, 128, 128, 1000, 0)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Less(t, len(tc.data), 5<<20, "the attack must fit the upload cap to be an attack")
			est := estimateFor(t, tc.data, storeMaxDim)
			var err error
			got := measure(func() { _, err = OptimizeForStore(context.Background(), tc.data) })
			t.Logf("file %6.1f KiB, estimate %6.1f MiB, allocated %6.1f MiB, peak HeapInuse %6.1f MiB, err=%v",
				float64(len(tc.data))/1024, float64(est)/mib, float64(got.total)/mib, float64(got.peakInuse)/mib, err)
			if est > DefaultBudgetBytes {
				require.ErrorIs(t, err, ErrTooLarge)
				assert.Less(t, got.total, uint64(4*mib), "refusal must come before the decode")
				return
			}
			if !bytes.Contains(tc.data[:40], []byte("ALPH")) {
				require.NoError(t, err)
			}
			assert.LessOrEqual(t, got.total, uint64(est),
				"allocated %d B but was charged %d B: Huffman groups under-counted", got.total, est)
		})
	}
}

// TestVP8LProbe_ChargeCoversTheDecodeOfMutatedStreams holds the probe to the
// decoder on streams no encoder writes: deterministic byte mutations of
// many-groups bitstreams (the 5-byte header kept, so the frame stays small).
// Whatever the decoder makes of each — success or any error — it must not
// allocate more than the probe charged, and a stream the decoder accepts must
// be one the probe could follow.
func TestVP8LProbe_ChargeCoversTheDecodeOfMutatedStreams(t *testing.T) {
	seeds := [][]byte{
		chunkBody(t, testsupport.StreamWebPLosslessGroups(t, 24, 20, 30, 11, false)),
		chunkBody(t, testsupport.StreamWebPLosslessGroups(t, 16, 16, 16, 0, false)),
		chunkBody(t, testsupport.StreamWebPLossless(t, 40, 9, false, 4)),
		chunkBody(t, testsupport.StreamWebPLossless(t, 33, 7, false, 200)),
	}
	const mutations = 1500
	rng := rand.New(rand.NewPCG(1, 2))
	var decoded, followed, skipped int
	for i := range mutations {
		stream := bytes.Clone(seeds[i%len(seeds)])
		for range 1 + rng.IntN(3) {
			j := 5 + rng.IntN(len(stream)-5)
			stream[j] ^= byte(1 << rng.IntN(8))
		}
		if rng.IntN(4) == 0 {
			stream = stream[:5+rng.IntN(len(stream)-5)]
		}
		charge, ok := vp8lBytes(stream)
		if !ok {
			charge = vp8lWorstBytes(vp8lHeaderDims(stream))
		} else {
			followed++
		}
		if charge > 64*mib {
			skipped++ // the worst-case charge; decoding it here only costs time
			continue
		}
		var err error
		got := measure(func() { _, err = webp.Decode(bytes.NewReader(wrapVP8L(stream))) })
		if err == nil {
			decoded++
			require.True(t, ok, "mutation %d: the decoder accepted a stream the probe could not follow", i)
		}
		require.LessOrEqual(t, got.total, uint64(charge+probeSlack),
			"mutation %d (decode err %v): allocated %d B, charged %d B", i, err, got.total, charge)
	}
	t.Logf("%d mutations: %d decoded, %d followed by the probe, %d charged the worst case and not decoded", mutations, decoded, followed, skipped)
}

// probeSlack is what webp.Decode allocates around vp8l.Decode (the RIFF
// reader, the image header) and the probe does not model.
const probeSlack = 64 << 10

// TestVP8LProbe_FollowsLibwebpOutput runs the probe over what a real encoder
// writes — libwebp's cwebp 1.6.0, from two synthetic 200×150 images: a noisy
// gradient with a soft alpha edge (lossless at -z 0 and -z 9: predictor,
// cross-colour and subtract-green transforms, colour cache, meta prefix
// codes; and lossy with a VP8L-compressed ALPH chunk) and a six-colour
// pattern (colour indexing). The probe must follow every stream, and what it
// counts must cover what the decoder allocates, closely: it mirrors the
// decoder, the rest of the estimate is not slack for it.
func TestVP8LProbe_FollowsLibwebpOutput(t *testing.T) {
	files, err := filepath.Glob("testdata/libwebp/*.webp")
	require.NoError(t, err)
	require.Len(t, files, 4)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			require.NoError(t, err)
			c := webpChunksOf(data)
			var probed int64
			ok := true
			switch {
			case c.image == "VP8L":
				probed, ok = vp8lBytes(c.imageBody)
			case c.hasAlpha:
				require.Equal(t, byte(1), c.alpha[0]&0x03, "fixture's ALPH must be VP8L-compressed")
				probed, ok = vp8lBodyBytes(200, 150, c.alpha[1:])
			}
			require.True(t, ok, "the probe could not follow libwebp's stream")
			got := measure(func() { _, err = webp.Decode(bytes.NewReader(data)) })
			require.NoError(t, err)
			if c.image == "VP8L" {
				assert.LessOrEqual(t, got.total, uint64(probed+probeSlack))
			}
			est := estimateFor(t, data, storeMaxDim)
			opt := measure(func() { _, err = OptimizeForStore(context.Background(), data) })
			require.NoError(t, err)
			assert.LessOrEqual(t, opt.total, uint64(est))
			t.Logf("probe %.1f KiB, decode allocated %.1f KiB; estimate %.2f MiB, Optimize allocated %.2f MiB",
				float64(probed)/1024, float64(got.total)/1024, float64(est)/mib, float64(opt.total)/mib)
		})
	}
}

// TestVP8LProbe_FollowsWhatTheDecoderAccepts: the probe reaches the end of
// every stream the fixtures write, whatever the transforms and codes.
func TestVP8LProbe_FollowsWhatTheDecoderAccepts(t *testing.T) {
	for _, data := range [][]byte{
		testsupport.StreamWebPLossless(t, 37, 23, false, 0),
		testsupport.StreamWebPLossless(t, 37, 23, false, 2),
		testsupport.StreamWebPLossless(t, 37, 23, false, 16),
		testsupport.StreamWebPLossless(t, 37, 23, false, 256),
		testsupport.StreamWebPLosslessGroups(t, 37, 23, 1, 0, false),
		testsupport.StreamWebPLosslessGroups(t, 37, 23, 59, 3, false),
		testsupport.StreamWebPLosslessGroups(t, 3, 3, 2600, 11, false),
	} {
		_, err := webp.Decode(bytes.NewReader(data))
		require.NoError(t, err)
		_, ok := vp8lBytes(chunkBody(t, data))
		assert.True(t, ok)
	}
}

func TestVP8LProbe_RefusesWhatItCannotFollow(t *testing.T) {
	good := chunkBody(t, testsupport.StreamWebPLosslessGroups(t, 16, 16, 8, 0, false))
	for name, stream := range map[string][]byte{
		"empty":         nil,
		"bad signature": append([]byte{0x2e}, good[1:]...),
		"bad version":   func() []byte { s := bytes.Clone(good); s[4] |= 0x20; return s }(),
		"cut in trees":  good[:20],
	} {
		_, ok := vp8lBytes(stream)
		assert.False(t, ok, name)
	}
	_, ok := vp8lBodyBytes(0, 1, good[5:])
	assert.False(t, ok, "a zero side")
	_, ok = vp8lBodyBytes(1<<14+1, 1, good[5:])
	assert.False(t, ok, "wider than VP8L allows")

	// The worst case charges 2600 of the largest groups: every image pays it.
	assert.Greater(t, vp8lWorstBytes(1, 1), int64(200*mib))
	// An unfollowable chunk is charged that worst case, not its area.
	riff := testsupport.StreamWebPLosslessGroups(t, 16, 16, 8, 0, false)
	cut := riff[:len(riff)-len(good)+20]
	assert.GreaterOrEqual(t, decodeBytes("webp", nil, 16, 16, cut), vp8lWorstBytes(16, 16))
}

func TestVP8LProbe_ALPHNeedsMethodOne(t *testing.T) {
	data := testsupport.StreamWebPAlphaGroups(t, 64, 64, 64, 11)
	c := webpChunksOf(data)
	require.True(t, c.hasAlpha)
	withProbe := webpAlphaBytes(64, 64, c)
	c.alpha = append([]byte{0}, c.alpha[1:]...) // method 0: raw bytes
	assert.Equal(t, int64(64*64), webpAlphaBytes(64, 64, c))
	assert.Greater(t, withProbe, int64(64*64*8))
	c.alpha = []byte{1} // method 1 with nothing after it
	assert.Equal(t, 64*64+vp8lWorstBytes(64, 64), webpAlphaBytes(64, 64, c))
}

// chunkBody returns the VP8L chunk of a WebP file.
func chunkBody(t *testing.T, data []byte) []byte {
	t.Helper()
	c := webpChunksOf(data)
	require.Equal(t, "VP8L", c.image)
	return c.imageBody
}

func wrapVP8L(stream []byte) []byte {
	body := append([]byte("WEBPVP8L"), 0, 0, 0, 0)
	body[8], body[9], body[10], body[11] = byte(len(stream)), byte(len(stream)>>8), byte(len(stream)>>16), byte(len(stream)>>24)
	body = append(body, stream...)
	if len(stream)%2 == 1 {
		body = append(body, 0)
	}
	n := len(body)
	return append([]byte{'R', 'I', 'F', 'F', byte(n), byte(n >> 8), byte(n >> 16), byte(n >> 24)}, body...)
}

func vp8lHeaderDims(stream []byte) (int64, int64) {
	cfg, err := webp.DecodeConfig(bytes.NewReader(wrapVP8L(stream)))
	if err != nil {
		return 1, 1
	}
	return int64(cfg.Width), int64(cfg.Height)
}
