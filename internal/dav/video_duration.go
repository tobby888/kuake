package dav

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// videoDuration reads total seconds from a cached prefix, or zero when the
// container has no usable timing metadata there (e.g. a trailing moov).
func videoDuration(head []byte) float64 {
	head = head[:min(len(head), 1<<20)]
	var seconds float64
	be := binary.BigEndian
	if len(head) >= 4 && be.Uint32(head) == 0x1a45dfa3 {
		seconds = matroskaDuration(head)
	} else {
		h := movieBox(movieBox(head, "moov"), "mvhd")
		switch {
		case len(h) >= 20 && h[0] == 0 && be.Uint32(h[16:]) != math.MaxUint32:
			seconds = float64(be.Uint32(h[16:])) / float64(be.Uint32(h[12:]))
		case len(h) >= 32 && h[0] == 1 && be.Uint64(h[24:]) != math.MaxUint64:
			seconds = float64(be.Uint64(h[24:])) / float64(be.Uint32(h[20:]))
		}
	}
	if seconds > 0 && !math.IsInf(seconds, 1) {
		return seconds
	}
	return 0
}

// A moov may extend past the prefix while its mvhd is already complete.
func movieBox(b []byte, name string) []byte {
	for len(b) >= 8 {
		size, header := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		if size == 1 && len(b) >= 16 {
			size, header = binary.BigEndian.Uint64(b[8:]), 16
		}
		if name == "moov" {
			size = min(size, uint64(len(b)))
		}
		if size < header || size > uint64(len(b)) {
			return nil
		}
		if string(b[4:8]) == name {
			return b[header:size]
		}
		b = b[size:]
	}
	return nil
}

func ebmlUint(b []byte) (v uint64) {
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v
}

// Walk Segment → Info by element boundaries. SeekHead can also contain the
// Info ID, and the time scale can appear after Duration.
func matroskaDuration(b []byte) float64 {
	scale, duration := uint64(1_000_000), 0.0
	depth := 0
	for len(b) > 0 {
		i := 1 + bits.LeadingZeros8(b[0])
		if i > 4 || i >= len(b) {
			return 0
		}
		n := 1 + bits.LeadingZeros8(b[i])
		if n > 8 || i+n > len(b) {
			return 0
		}
		id := ebmlUint(b[:i])
		mask := uint64(1)<<(7*n) - 1
		size := ebmlUint(b[i:i+n]) & mask
		b = b[i+n:]
		switch {
		case depth == 0 && id == 0x18538067: // Segment may have unknown size
			if size != mask && size < uint64(len(b)) {
				b = b[:size]
			}
			depth = 1
			continue
		case size == mask || size > uint64(len(b)):
			return 0
		case depth == 1 && id == 0x1549a966: // Info
			b, depth = b[:size], 2
			continue
		case depth == 2 && id == 0x2ad7b1: // TimecodeScale, ns per tick
			if size == 0 || size > 8 {
				return 0
			}
			scale = ebmlUint(b[:size])
		case depth == 2 && id == 0x4489: // Duration in ticks
			switch size {
			case 4:
				duration = float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
			case 8:
				duration = math.Float64frombits(binary.BigEndian.Uint64(b))
			default:
				return 0
			}
		}
		b = b[size:]
	}
	return duration * float64(scale) / 1e9
}
