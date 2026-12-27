package dav

import (
	"encoding/binary"
	"math"
	"testing"
)

func TestVideoDurationMP4(t *testing.T) {
	box := func(name string, data []byte) []byte {
		header := binary.BigEndian.AppendUint32(nil, uint32(len(data)+8))
		return append(append(header, name...), data...)
	}
	head := func(mvhd []byte) []byte {
		return append(box("ftyp", []byte("isom")), box("moov", box("mvhd", mvhd))...)
	}
	v0 := binary.BigEndian.AppendUint32(make([]byte, 12), 1000)
	v0 = binary.BigEndian.AppendUint32(v0, 7200500)
	v1 := binary.BigEndian.AppendUint32(make([]byte, 20), 1000000)
	v1[0] = 1
	v1 = binary.BigEndian.AppendUint64(v1, 7200500000)
	for _, data := range [][]byte{head(v0), head(v1)} {
		if got := videoDuration(data); got != 7200.5 {
			t.Errorf("duration = %v", got)
		}
		for i := range data {
			if got := videoDuration(data[:i]); got != 0 {
				t.Fatalf("truncated at %d: duration = %v", i, got)
			}
		}
	}
	if videoDuration(box("mdat", head(v0))) != 0 {
		t.Error("found movie header inside media data")
	}
	if got := videoDuration(append(binary.BigEndian.AppendUint64([]byte("\x00\x00\x00\x01moov"), 2<<20), box("mvhd", v0)...)); got != 7200.5 {
		t.Errorf("extended moov crossing prefix: duration = %v", got)
	}
	binary.BigEndian.PutUint32(v0[16:], math.MaxUint32)
	binary.BigEndian.PutUint64(v1[24:], math.MaxUint64)
	if videoDuration(head(v0)) != 0 || videoDuration(head(v1)) != 0 {
		t.Error("accepted unknown duration")
	}
}

func TestVideoDurationMatroska(t *testing.T) {
	// EBML header, unknown-size Segment and a SeekHead referring to Info.
	prefix := "\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x11\x4d\x9b\x74\x84\x15\x49\xa9\x66"
	info := func(fields []byte) []byte {
		return append(append([]byte(prefix+"\x15\x49\xa9\x66"), 0x80|byte(len(fields))), fields...)
	}
	f32 := binary.BigEndian.AppendUint32([]byte("\x44\x89\x84"), math.Float32bits(125000))
	if got := videoDuration(info(f32)); got != 125 {
		t.Errorf("default scale: duration = %v", got)
	}
	// A one-byte unknown size doesn't limit the segment to 127 bytes.
	prefix += "\xec\x40\x80" + string(make([]byte, 128))
	f64 := binary.BigEndian.AppendUint64([]byte("\x44\x89\x88"), math.Float64bits(7500.25))
	data := info(append(f64, "\x2a\xd7\xb1\x84\x3b\x9a\xca\x00"...))
	if got := videoDuration(data); got != 7500.25 {
		t.Errorf("explicit scale after duration: duration = %v", got)
	}
	for i := range data {
		if got := videoDuration(data[:i]); got != 0 {
			t.Fatalf("truncated at %d: duration = %v", i, got)
		}
	}
	for _, v := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		binary.BigEndian.PutUint64(f64[3:], math.Float64bits(v))
		if got := videoDuration(info(f64)); got != 0 {
			t.Errorf("invalid input %v: duration = %v", v, got)
		}
	}
}

func TestMinuteBytes(t *testing.T) {
	for _, tc := range []struct {
		size    int64
		seconds float64
		want    int64
	}{
		{16729249123, 5251.168, 64 << 20},
		{1 << 30, 3600, 17895698},
		{2 << 30, 0, 32 << 20},
		{100 << 20, 0, 10 << 20},
		{2 << 30, 5, 64 << 20},
		{32 << 20, 30, 32 << 20},
		{4096, 0, 4096},
	} {
		if got := minuteBytes(tc.size, tc.seconds); got != tc.want {
			t.Errorf("%d bytes over %.3f s: got %d, want %d", tc.size, tc.seconds, got, tc.want)
		}
	}
}
