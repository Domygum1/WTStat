package main

import (
	"testing"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
)

func TestGroundSyncSkipsWeaponAmmoBeforeNextUnit(t *testing.T) {
	// The tail contains a weapon record with two ammo counts. The next
	// unit starts at the first byte boundary after the seeker flag.
	packet := make([]byte, 16)
	packet[0] = 0x60  // No aim point, weapon list present, weapon record present.
	packet[10] = 0x40 // Ammo count 2 at bit offset 75, after the nine-byte header.
	packet[15] = 0x80 // The next unit has a record.
	reader := danet.NewBitReader(packet)
	if _, err := readGroundSyncTail(reader, 1); err != nil {
		t.Fatal(err)
	}
	if reader.BitOffset != 120 || !groundBit(reader) {
		t.Fatalf("next unit is not aligned at bit 120, got bit %d", reader.BitOffset)
	}
}
