package quark

import (
	"errors"
	"math"
	"testing"
)

func TestUploadLayoutLargeSizes(t *testing.T) {
	for _, tc := range []struct {
		size, preferred, wantSize int64
		wantCount                 int
	}{
		{0, 1 << 20, 1 << 20, 1},
		{1, math.MaxInt64, maxOSSPartSize, 1},
		{1 << 40, 10 << 20, ((1 << 40) + 9999) / 10000, 10000},
		{maxOSSPartSize * 10000, 10 << 20, maxOSSPartSize, 10000},
	} {
		part, count, err := uploadLayout(tc.size, tc.preferred)
		if err != nil || part != tc.wantSize || count != tc.wantCount {
			t.Errorf("size %d: got part=%d count=%d err=%v", tc.size, part, count, err)
		}
	}
	if _, _, err := uploadLayout(math.MaxInt64, 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversize upload error=%v", err)
	}
}
