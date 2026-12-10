package main

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
)

func TestReadSeekerStateAcrossReplayLayouts(t *testing.T) {
	tests := []struct {
		size uint16
		bits byte
		want uint8
	}{
		{607, 7, 1}, {609, 7, 1}, {609, 1, 2}, {639, 4, 3},
		{641, 4, 3}, {641, 5, 3}, {283, 0, 4}, {609, 0, 0}, {285, 7, 0},
	}
	for _, test := range tests {
		data := make([]byte, (int(test.size)+7)/8)
		data[1] = test.bits << 5
		reader := danet.NewBitReader(data)
		if got := readSeekerState(reader, test.size); got != test.want || reader.BitOffset != 0 {
			t.Errorf("size %d, bits %d: got state %d offset %d; want %d with unchanged offset", test.size, test.bits, got, reader.BitOffset, test.want)
		}
	}
}

func TestReadRadarTargetAcrossLayouts(t *testing.T) {
	want := [3]float64{-10259, 8698, 11482}
	for _, layout := range []struct {
		size uint16
		pos  int
	}{{607, 11}, {609, 12}} {
		raw := make([]byte, (layout.size+7)/8)
		var coordinates [12]byte
		for i, value := range want {
			binary.LittleEndian.PutUint32(coordinates[i*4:], math.Float32bits(float32(value)))
		}
		for i := range len(coordinates) * 8 {
			if coordinates[i/8]&(0x80>>(i%8)) != 0 {
				offset := layout.pos + i
				raw[offset/8] |= 0x80 >> (offset % 8)
			}
		}
		reader := danet.NewBitReader(raw)
		if got := readRadarTarget(reader, layout.size); got != want || reader.BitOffset != 0 {
			t.Errorf("size %d: got %v at offset %d, want %v at offset 0", layout.size, got, reader.BitOffset, want)
		}
	}
}
