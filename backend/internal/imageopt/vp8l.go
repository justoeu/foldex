package imageopt

import (
	"errors"
	"io"
	"math/bits"
	"slices"
)

// A lossless WebP's cost is not its area. golang.org/x/image/vp8l builds a
// group of five Huffman trees for every entropy ("meta prefix") code the
// bitstream declares — up to 2600 of them — and each group costs from 2.7 KiB
// (the trees' look-up tables) to ~80 KiB (trees over the 2328-symbol green
// alphabet a colour cache allows, plus the code-length scratch every tree
// decode allocates). A tree costs the encoder a few bytes, so a 204×204 image
// with 2599 groups charged 5.2 MiB by area allocated 156 MiB. Unused groups
// are parsed too: a 1×1 image can declare 2600 groups and reference one.
//
// vp8lProbe walks the bitstream exactly as vp8l.Decode does — the transforms
// and their sub-images, the colour cache, the entropy image, every tree's code
// lengths — and adds up what the decoder allocates on the way, stopping before
// the main pixel data (whose buffer is a known 4·w·h). It mirrors x/image
// v0.48.0 (vp8l/decode.go, vp8l/huffman.go); the Huffman tree below is a port
// of that package's hTree, so it accepts and rejects the same streams and
// consumes the same bits. Where the probe is more lenient than the decoder
// (it skips validating trees the decoder may build) it only counts more.
//
// The probe's own memory is bounded and small: one code-length buffer of at
// most 2328 entries, five scratch trees and one int64 per group — under
// 100 KiB at worst, ~15 KiB measured on a 2600-group stream. It
// does not keep the entropy image: the highest group index is the highest
// LITERAL (red<<8|green) it carries, because LZ77 copies and colour-cache hits
// only repeat pixels already written. Its CPU is a fraction of the decode it
// gates (no main-image pixels, no inverse transforms): ≤ 35 ms measured on
// the worst 2600-group stream, while the decode it prices took 183 MiB.

const (
	// vp8lMaxGroups mirrors x/image's maxHuffImageSize: a meta prefix image
	// whose highest index reaches it is rejected.
	vp8lMaxGroups = 2600
	// vp8lTreeBytes is sizeof(vp8l.hTree): a slice header plus a [128]uint32
	// look-up table. A group (hGroup) is five of them.
	vp8lTreeBytes  = 24 + 128*4
	vp8lGroupBytes = 5 * vp8lTreeBytes
	// vp8lReaderBytes is the bufio.Reader webp wraps around a VP8L chunk
	// (VP8X files) or vp8l.Decode wraps around a reader without ReadByte.
	vp8lReaderBytes = 2 * 4096
	// vp8lMaxCacheBits is the largest colour cache the decoder accepts.
	vp8lMaxCacheBits = 11
)

var (
	errVP8LProbe = errors.New("vp8l probe: stream not followable")

	vp8lCodeLengthOrder = [19]uint8{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	vp8lRepeatBits      = [3]uint8{2, 3, 7}
	vp8lRepeatOffsets   = [3]uint8{3, 3, 11}
	// vp8lAlphabets: green (+ colour cache), red, blue, alpha, distance.
	vp8lAlphabets = [5]uint32{256 + 24, 256, 256, 256, 40}
)

// vp8lBytes returns what vp8l.Decode allocates for a complete VP8L bitstream
// (starting at the 0x2f signature). ok is false when the probe cannot follow
// the stream; the caller then charges vp8lWorstBytes.
func vp8lBytes(stream []byte) (n int64, ok bool) {
	p := vp8lProbe{data: stream}
	defer p.recoverInto(&ok)
	magic := p.read(8)
	w := p.read(14) + 1
	h := p.read(14) + 1
	p.read(1) // alpha hint
	if version := p.read(3); p.err != nil || magic != 0x2f || version != 0 {
		return 0, false
	}
	if err := p.image(int32(w), int32(h)); err != nil {
		return 0, false
	}
	return p.bytes, true
}

// vp8lBodyBytes is vp8lBytes for a bitstream whose 5-byte header is implied —
// a WebP ALPH chunk, which x/image decodes as a w×h VP8L image.
func vp8lBodyBytes(w, h int64, body []byte) (n int64, ok bool) {
	if w < 1 || h < 1 || w > 1<<14 || h > 1<<14 {
		return 0, false
	}
	p := vp8lProbe{data: body}
	defer p.recoverInto(&ok)
	if err := p.image(int32(w), int32(h)); err != nil {
		return 0, false
	}
	return p.bytes, true
}

// vp8lWorstBytes is what vp8l.Decode can allocate for a w×h image whatever the
// stream says: 2600 groups of the largest trees (colour cache at 11 bits),
// every sub-image at its largest, the frame and a colour-indexing copy. It is
// charged when the probe cannot follow a stream (which the decoder then
// rejects, but only after allocating what it reached).
func vp8lWorstBytes(w, h int64) int64 {
	tiles := vp8lTiles(w, 2) * vp8lTiles(h, 2)
	group := int64(vp8lGroupBytes)
	for j, a := range vp8lAlphabets {
		if j == 0 {
			a += 1 << vp8lMaxCacheBits
		}
		group += vp8lTreeWorst(int64(a))
	}
	cache := allocBytes(4 << vp8lMaxCacheBits)
	// Three sub-images (predictor, cross-colour, palette) and the entropy
	// image: one group each, a colour cache each, at most one pixel per 4×4
	// tile (the palette: at least 256 entries' room).
	sub := 4 * (allocBytes(max(4*tiles, 4*256)) + cache + group)
	main := vp8lMaxGroups*group + allocBytes(2*vp8lMaxGroups) + cache + allocBytes(4*w*h)
	return vp8lReaderBytes + sub + main + allocBytes(4*w*h) // + colour-indexing copy
}

func vp8lTreeWorst(alphabet int64) int64 {
	return vp8lTreeBytes + allocBytes(8*37) + allocBytes(4*19) + // code-length tree
		2*allocBytes(4*alphabet) + allocBytes(8*(2*alphabet-1)) // lengths, codes, nodes
}

func vp8lTiles(size, bits int64) int64 { return (size + 1<<bits - 1) >> bits }

// allocBytes rounds a request up the way Go's allocator may: size classes up
// to 32 KiB waste at most 12.5%, larger objects take whole 8 KiB pages.
func allocBytes(n int64) int64 {
	switch {
	case n <= 0:
		return 0
	case n <= 32<<10:
		return n + n/8 + 16
	}
	return roundUp(n, 8<<10)
}

// vp8lProbe reads like x/image's decoder (LSB-first, a byte at a time) and
// keeps the first error it meets: once err is set every read yields zero and
// every loop stops, so the walk below reads as the decoder's control flow
// without an error check after each field.
type vp8lProbe struct {
	data  []byte
	pos   int
	bits  uint32
	nBits uint32
	err   error
	bytes int64

	lengths []uint32        // code-length scratch, reused
	clTree  vp8lHuffTree    // code-length code, reused
	trees   [5]vp8lHuffTree // the single group of a sub-image, reused
}

func (p *vp8lProbe) recoverInto(ok *bool) {
	if recover() != nil {
		*ok = false
	}
}

func (p *vp8lProbe) charge(n int64) { p.bytes += allocBytes(n) }

func (p *vp8lProbe) fail(err error) {
	if p.err == nil {
		p.err = err
	}
}

// ReadByte is the decoder's io.ByteReader: io.EOF at the end, which next()
// treats differently from a failed read.
func (p *vp8lProbe) ReadByte() (byte, error) {
	if p.pos >= len(p.data) {
		return 0, io.EOF
	}
	c := p.data[p.pos]
	p.pos++
	return c, nil
}

// read mirrors decoder.read.
func (p *vp8lProbe) read(n uint32) uint32 {
	for p.err == nil && p.nBits < n {
		c, err := p.ReadByte()
		if err != nil {
			p.fail(io.ErrUnexpectedEOF)
			break
		}
		p.bits |= uint32(c) << p.nBits
		p.nBits += 8
	}
	if p.err != nil {
		return 0
	}
	u := p.bits & (1<<n - 1)
	p.bits >>= n
	p.nBits -= n
	return u
}

func nTiles32(size int32, bits uint32) int32 { return (size + 1<<bits - 1) >> bits }

// image mirrors vp8l.Decode after the header.
func (p *vp8lProbe) image(w, h int32) error {
	p.bytes += vp8lReaderBytes
	var seen [4]bool
	for p.err == nil && p.read(1) != 0 {
		typ := p.read(2)
		w = p.transform(typ, w, h)
		if seen[typ] {
			p.fail(errVP8LProbe) // "repeated transform", after it was decoded
		}
		seen[typ] = true
	}
	if p.err == nil {
		p.pix(w, h, 0, true)
	}
	return p.err
}

// transform mirrors decodeTransform and charges the inverse transform's
// allocation (only colour indexing with packed pixels allocates one). It
// returns the width the pixels are coded at.
func (p *vp8lProbe) transform(typ uint32, w, h int32) int32 {
	switch typ {
	case 0, 1: // predictor, cross-colour
		b := p.read(3) + 2
		p.pix(nTiles32(w, b), nTiles32(h, b), 0, false)
	case 3: // colour indexing
		n := p.read(8) + 1
		p.pix(int32(n), 1, 4*256, false)
		b := paletteBits(n)
		if b > 0 {
			p.charge(4 * int64(w) * int64(h))
		}
		return nTiles32(w, b)
	}
	return w // subtract green: in place
}

// paletteBits is how many bits of packing a palette of n colours gets.
func paletteBits(n uint32) uint32 {
	switch {
	case n <= 2:
		return 3
	case n <= 4:
		return 2
	case n <= 16:
		return 1
	}
	return 0
}

// pix mirrors decodePix. For a sub-image (top == false) it walks the pixels
// to reach the bits after them, and returns the highest literal group index
// (red<<8|green) — what an entropy image's decode would yield. The top-level
// image stops after its trees: what follows is pixel data, whose buffer is
// charged here.
func (p *vp8lProbe) pix(w, h, minCap int32, top bool) int {
	ccBits := p.cacheBits()
	groups, kept := 1, 1
	if top {
		groups, kept = p.meta(w, h)
	}
	p.charge(int64(kept) * vp8lGroupBytes)
	p.groups(groups, kept, ccBits, top)
	p.charge(max(4*int64(w)*int64(h), int64(minCap)))
	if top || p.err != nil {
		return 0
	}
	return p.walk(w, int64(w)*int64(h), ccBits)
}

// cacheBits reads the colour cache parameters and charges the cache.
func (p *vp8lProbe) cacheBits() uint32 {
	if p.read(1) == 0 {
		return 0
	}
	b := p.read(4)
	if b < 1 || b > vp8lMaxCacheBits {
		p.fail(errVP8LProbe) // "invalid color cache parameters"
		return 0
	}
	p.charge(4 << b)
	return b
}

// meta reads the top-level meta prefix image and returns how many groups the
// decoder parses (highest index + 1) and how many it can keep: all of them,
// unless it remaps — then only those a tile references, at most one per tile.
func (p *vp8lProbe) meta(w, h int32) (groups, kept int) {
	if p.read(1) == 0 {
		return 1, 1
	}
	hBits := p.read(3) + 2
	tw, th := nTiles32(w, hBits), nTiles32(h, hBits)
	maxIndex := p.pix(tw, th, 0, false)
	if maxIndex >= vp8lMaxGroups {
		p.fail(errVP8LProbe) // "too many Huffman trees"
		return 1, 1
	}
	groups = maxIndex + 1
	tiles := int(tw) * int(th)
	if maxIndex < 1000 && maxIndex < tiles {
		return groups, groups
	}
	p.charge(2 * int64(groups)) // the index remap table
	return groups, min(groups, tiles)
}

// groups parses every group's trees. Parsing (code lengths) is charged for
// each; building (nodes and canonical codes) only for the groups the decoder
// keeps. Which those are takes the entropy image to tell, so when it keeps
// fewer than it parses, the probe charges the costliest builds.
func (p *vp8lProbe) groups(groups, kept int, ccBits uint32, top bool) {
	var builds []int64
	for i := 0; i < groups && p.err == nil; i++ {
		build := p.group(ccBits, top)
		if kept < groups {
			builds = append(builds, build)
		} else {
			p.bytes += build
		}
	}
	slices.Sort(builds)
	for _, b := range builds[len(builds)-min(kept, len(builds)):] {
		p.bytes += b
	}
}

// group parses one group's five trees and returns what building them costs.
// A sub-image's group is built (into p.trees), since its pixels are walked;
// the top-level groups are only counted.
func (p *vp8lProbe) group(ccBits uint32, top bool) int64 {
	var build int64
	for j, alphabet := range vp8lAlphabets {
		if j == 0 && ccBits > 0 {
			alphabet += 1 << ccBits
		}
		var dst *vp8lHuffTree
		if !top {
			dst = &p.trees[j]
		}
		build += p.tree(dst, alphabet)
	}
	return build
}

// tree mirrors decodeHuffmanTree. It charges what parsing the code costs and
// returns what BUILDING it costs; dst == nil counts without building.
func (p *vp8lProbe) tree(dst *vp8lHuffTree, alphabet uint32) int64 {
	if p.read(1) != 0 {
		return p.simpleTree(dst, alphabet)
	}
	return p.normalTree(dst, alphabet)
}

// simpleTree: one or two literal symbols. Building costs the nodes only.
func (p *vp8lProbe) simpleTree(dst *vp8lHuffTree, alphabet uint32) int64 {
	var syms [2]uint32
	n := p.read(1) + 1
	first := p.read(1)
	syms[0] = p.read(7*first + 1)
	if n == 2 {
		syms[1] = p.read(8)
	}
	if dst != nil && p.err == nil {
		p.fail(dst.buildSimple(n, syms, alphabet))
	}
	return allocBytes(8 * int64(2*n-1))
}

// normalTree: code lengths coded by a code-length code. Parsing allocates the
// code-length code's tree and an alphabet-sized length array; building
// allocates the nodes and, past one symbol, alphabet-sized canonical codes.
func (p *vp8lProbe) normalTree(dst *vp8lHuffTree, alphabet uint32) int64 {
	nCodes := p.read(4) + 4
	var clLengths [19]uint32
	for i := range nCodes {
		clLengths[vp8lCodeLengthOrder[i]] = p.read(3)
	}
	if cap(p.lengths) < int(alphabet) {
		p.lengths = make([]uint32, alphabet)
	}
	lengths := p.lengths[:alphabet]
	clear(lengths)
	p.bytes += vp8lTreeBytes // the code-length hTree, should it escape
	p.charge(4 * int64(alphabet))
	p.codeLengths(lengths, clLengths[:])
	if dst != nil && p.err == nil {
		p.fail(dst.build(lengths))
	}
	return vp8lBuildBytes(nonZero(lengths), alphabet)
}

// vp8lBuildBytes is what hTree.build allocates for n used symbols of an
// alphabet: 2n-1 nodes, and the canonical codes when there is more than one.
func vp8lBuildBytes(n int, alphabet uint32) int64 {
	var b int64
	if n > 0 {
		b += allocBytes(8 * int64(2*n-1))
	}
	if n > 1 {
		b += allocBytes(4 * int64(alphabet))
	}
	return b
}

// codeLengths mirrors decodeCodeLengths.
func (p *vp8lProbe) codeLengths(dst, clLengths []uint32) {
	p.bytes += vp8lBuildBytes(nonZero(clLengths), uint32(len(clLengths)))
	h := &p.clTree
	if err := h.build(clLengths); err != nil {
		p.fail(err)
		return
	}
	maxSymbol := p.maxSymbol(len(dst))
	// A one-symbol code-length code costs no bits per length: the decoder
	// loops over the alphabet reading nothing, and so would the probe — 6M
	// empty reads for 2600 groups. A literal length (< 16) fills directly.
	if root := h.nodes[0]; root.children == vp8lLeaf && root.symbol < 16 {
		for i := range min(maxSymbol, len(dst)) {
			dst[i] = root.symbol
		}
		return
	}
	prev := uint32(8)
	for symbol := 0; symbol < len(dst) && maxSymbol > 0 && p.err == nil; maxSymbol-- {
		symbol, prev = p.codeLength(h, dst, symbol, prev)
	}
}

// maxSymbol reads how many code lengths follow (all of them by default).
func (p *vp8lProbe) maxSymbol(n int) int {
	if p.read(1) == 0 {
		return n
	}
	k := p.read(3)
	ms := int(p.read(2+2*k)) + 2
	if ms > n {
		p.fail(errVP8LProbe) // "invalid code lengths"
	}
	return ms
}

// codeLength decodes one code-length symbol at dst[symbol]: a literal length,
// or a run (16 repeats the previous non-zero length, 17 and 18 zeros).
func (p *vp8lProbe) codeLength(h *vp8lHuffTree, dst []uint32, symbol int, prev uint32) (int, uint32) {
	cl := h.next(p)
	if cl < 16 {
		dst[symbol] = cl
		if cl != 0 {
			prev = cl
		}
		return symbol + 1, prev
	}
	if cl > 18 {
		p.fail(errVP8LProbe)
		return len(dst), prev
	}
	repeat := int(p.read(uint32(vp8lRepeatBits[cl-16])) + uint32(vp8lRepeatOffsets[cl-16]))
	if symbol+repeat > len(dst) {
		p.fail(errVP8LProbe) // "invalid code lengths"
		return len(dst), prev
	}
	v := uint32(0)
	if cl == 16 {
		v = prev
	}
	for i := range repeat {
		dst[symbol+i] = v
	}
	return symbol + repeat, prev
}

// walk advances over a sub-image's n pixels with the group in p.trees,
// mirroring decodePix's pixel loop and its bounds checks, and returns the
// highest literal red<<8|green it saw.
func (p *vp8lProbe) walk(w int32, n int64, ccBits uint32) int {
	cacheSize := uint32(0)
	if ccBits > 0 {
		cacheSize = 1 << ccBits
	}
	maxIndex := 0
	for pos := int64(0); pos < n && p.err == nil; {
		green := p.trees[0].next(p)
		switch {
		case green < 256:
			maxIndex = max(maxIndex, p.literal(green))
			pos++
		case green < 256+24:
			pos = p.backRef(w, pos, n, green-256)
		default:
			if green-(256+24) >= cacheSize {
				p.fail(errVP8LProbe) // "invalid color cache index"
			}
			pos++
		}
	}
	return maxIndex
}

// literal reads the rest of a literal pixel and returns its group index.
func (p *vp8lProbe) literal(green uint32) int {
	red := p.trees[1].next(p)
	p.trees[2].next(p)
	p.trees[3].next(p)
	return int(red)<<8 | int(green)
}

// backRef reads an LZ77 copy at pos and returns the position after it.
func (p *vp8lProbe) backRef(w int32, pos, n int64, lengthSym uint32) int64 {
	length := int64(p.lz77Param(lengthSym))
	dist := int64(vp8lDistance(w, p.lz77Param(p.trees[4].next(p))))
	if pos+length > n || pos-dist < 0 {
		p.fail(errVP8LProbe) // "invalid LZ77 parameters"
		return n
	}
	return pos + length
}

func (p *vp8lProbe) lz77Param(symbol uint32) uint32 {
	if symbol < 4 {
		return symbol + 1
	}
	extra := (symbol - 2) >> 1
	offset := (2 + symbol&1) << extra
	return offset + p.read(extra) + 1
}

// vp8lDistance mirrors distanceMap.
func vp8lDistance(w int32, code uint32) int32 {
	if int32(code) > int32(len(vp8lDistanceTable)) {
		return int32(code) - int32(len(vp8lDistanceTable))
	}
	d := int32(vp8lDistanceTable[code-1])
	if d := (d>>4)*w + 8 - d&0xf; d >= 1 {
		return d
	}
	return 1
}

var vp8lDistanceTable = [120]uint8{
	0x18, 0x07, 0x17, 0x19, 0x28, 0x06, 0x27, 0x29, 0x16, 0x1a,
	0x26, 0x2a, 0x38, 0x05, 0x37, 0x39, 0x15, 0x1b, 0x36, 0x3a,
	0x25, 0x2b, 0x48, 0x04, 0x47, 0x49, 0x14, 0x1c, 0x35, 0x3b,
	0x46, 0x4a, 0x24, 0x2c, 0x58, 0x45, 0x4b, 0x34, 0x3c, 0x03,
	0x57, 0x59, 0x13, 0x1d, 0x56, 0x5a, 0x23, 0x2d, 0x44, 0x4c,
	0x55, 0x5b, 0x33, 0x3d, 0x68, 0x02, 0x67, 0x69, 0x12, 0x1e,
	0x66, 0x6a, 0x22, 0x2e, 0x54, 0x5c, 0x43, 0x4d, 0x65, 0x6b,
	0x32, 0x3e, 0x78, 0x01, 0x77, 0x79, 0x53, 0x5d, 0x11, 0x1f,
	0x64, 0x6c, 0x42, 0x4e, 0x76, 0x7a, 0x21, 0x2f, 0x75, 0x7b,
	0x31, 0x3f, 0x63, 0x6d, 0x52, 0x5e, 0x00, 0x74, 0x7c, 0x41,
	0x4f, 0x10, 0x20, 0x62, 0x6e, 0x30, 0x73, 0x7d, 0x51, 0x5f,
	0x40, 0x72, 0x7e, 0x61, 0x6f, 0x50, 0x71, 0x7f, 0x60, 0x70,
}

func nonZero(lengths []uint32) int {
	n := 0
	for _, l := range lengths {
		if l != 0 {
			n++
		}
	}
	return n
}

// vp8lHuffTree is a port of x/image/vp8l's hTree (BSD-style licence, The Go
// Authors): same node layout, same 7-bit look-up table, same acceptance of
// incomplete codes and same EOF behaviour, so a walk over it consumes exactly
// the bits the decoder does. limit plays the part of cap(nodes).
type vp8lHuffTree struct {
	nodes []vp8lHuffNode
	limit int
	lut   [1 << vp8lLUTBits]uint32
}

type vp8lHuffNode struct {
	symbol   uint32
	children int32 // 0 uninitialised, -1 leaf, else index of the first child
}

const (
	vp8lLUTBits = 7
	vp8lLUTMask = 1<<vp8lLUTBits - 1
	vp8lLeaf    = -1
)

func (h *vp8lHuffTree) reset(n int) {
	if cap(h.nodes) < n {
		h.nodes = make([]vp8lHuffNode, 1, n)
	}
	h.nodes = h.nodes[:1]
	h.nodes[0] = vp8lHuffNode{}
	h.limit = n
	h.lut = [1 << vp8lLUTBits]uint32{}
}

func rev8(v uint32) uint32 { return uint32(bits.Reverse8(uint8(v))) }

func (h *vp8lHuffTree) insert(symbol, code, length uint32) error {
	if symbol > 0xffff || length > 0xfe {
		return errVP8LProbe
	}
	base := h.fillLUT(symbol, code, length)
	n, err := h.descend(code, length, base)
	if err != nil {
		return err
	}
	switch h.nodes[n].children {
	case vp8lLeaf:
	case 0:
		h.nodes[n].children = vp8lLeaf
	default:
		return errVP8LProbe
	}
	h.nodes[n].symbol = symbol
	return nil
}

// fillLUT writes a short code's look-up entries and returns the table index
// a long code's first seven bits map to.
func (h *vp8lHuffTree) fillLUT(symbol, code, length uint32) uint32 {
	if length > vp8lLUTBits {
		return rev8((code>>(length-vp8lLUTBits))&0xff) >> (8 - vp8lLUTBits)
	}
	base := rev8(code&0xff) >> (8 - length)
	for i := 0; i < 1<<(vp8lLUTBits-length); i++ {
		h.lut[base|uint32(i)<<length] = symbol<<8 | (length + 1)
	}
	return base
}

// descend walks (creating) the path of code from the root and returns the
// node it ends at; past seven bits it records where a long code resumes.
func (h *vp8lHuffTree) descend(code, length, base uint32) (uint32, error) {
	n := uint32(0)
	for jump := vp8lLUTBits; length > 0; {
		length--
		switch h.nodes[n].children {
		case vp8lLeaf:
			return 0, errVP8LProbe
		case 0:
			// len grows 1, 3, 5… and limit is odd, so "full" is len == limit.
			if len(h.nodes) >= h.limit {
				return 0, errVP8LProbe
			}
			h.nodes[n].children = int32(len(h.nodes))
			h.nodes = append(h.nodes, vp8lHuffNode{}, vp8lHuffNode{})
		}
		n = uint32(h.nodes[n].children) + 1&(code>>length)
		jump--
		if jump == 0 && h.lut[base] == 0 {
			h.lut[base] = n << 8
		}
	}
	return n, nil
}

func (h *vp8lHuffTree) build(lengths []uint32) error {
	var n, last uint32
	for s, l := range lengths {
		if l != 0 {
			n++
			last = uint32(s)
		}
	}
	if n == 0 {
		return errVP8LProbe
	}
	h.reset(int(2*n - 1))
	if n == 1 {
		return h.insert(last, 0, 0)
	}
	var maxLen uint32
	var hist [16]uint32
	for _, l := range lengths {
		if l > 15 {
			return errVP8LProbe
		}
		maxLen = max(maxLen, l)
		hist[l]++
	}
	var next [16]uint32
	code := uint32(0)
	for l := 1; l < 16; l++ {
		code = (code + hist[l-1]) << 1
		next[l] = code
	}
	for s, l := range lengths {
		if l > 0 {
			if err := h.insert(uint32(s), next[l], l); err != nil {
				return err
			}
			next[l]++
		}
	}
	return nil
}

func (h *vp8lHuffTree) buildSimple(n uint32, syms [2]uint32, alphabet uint32) error {
	h.reset(int(2*n - 1))
	for i := range n {
		if syms[i] >= alphabet {
			return errVP8LProbe
		}
		if err := h.insert(syms[i], i, n-1); err != nil {
			return err
		}
	}
	return nil
}

// next mirrors hTree.next, including its EOF path: with no bytes left it
// still walks the bits it holds, so a one-symbol code decodes for free.
func (h *vp8lHuffTree) next(p *vp8lProbe) uint32 {
	if p.err != nil {
		return 0
	}
	var n uint32
	if p.nBits < vp8lLUTBits {
		c, err := p.ReadByte()
		if err != nil {
			return h.slow(p, 0)
		}
		p.bits |= uint32(c) << p.nBits
		p.nBits += 8
	}
	n = h.lut[p.bits&vp8lLUTMask]
	if b := n & 0xff; b != 0 {
		b--
		p.bits >>= b
		p.nBits -= b
		return n >> 8
	}
	p.bits >>= vp8lLUTBits
	p.nBits -= vp8lLUTBits
	return h.slow(p, n>>8)
}

// slow walks the tree a bit at a time from node n.
func (h *vp8lHuffTree) slow(p *vp8lProbe, n uint32) uint32 {
	for h.nodes[n].children != vp8lLeaf {
		if p.nBits == 0 {
			c, err := p.ReadByte()
			if err != nil {
				p.fail(io.ErrUnexpectedEOF)
				return 0
			}
			p.bits = uint32(c)
			p.nBits = 8
		}
		n = uint32(h.nodes[n].children) + 1&p.bits
		p.bits >>= 1
		p.nBits--
	}
	return h.nodes[n].symbol
}
