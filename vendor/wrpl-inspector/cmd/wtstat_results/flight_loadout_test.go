package main

import (
	"reflect"
	"testing"
)

func TestReadLauncherReload(t *testing.T) {
	body := []byte{0xff, 0x0f, 0x01, 0x46, 0xd0, 0x07, 0x00, 0x06, 0x08, 0x00, 0x05, 0x00, 0x6c}
	if eid, ref, ok := readLauncherReload(body); !ok || eid != 1 || ref != 0x80005 {
		t.Fatalf("unexpected reload: %x %x %t", eid, ref, ok)
	}
	body[8] = 10 // The replay also sends reloads for other weapon groups.
	if _, _, ok := readLauncherReload(body); ok {
		t.Fatal("accepted a group outside the external stores")
	}
	if _, _, ok := readLauncherReload(body[:8]); ok {
		t.Fatal("accepted a truncated reload")
	}
}

func TestFlightLoadoutRearmsSlots(t *testing.T) {
	const first = 0x80000
	loadout := flightLoadout{
		Items: []flightLoadoutItem{{Group: 8, Model: "missile", Count: 3}},
		slots: map[uint32]*flightLoadoutSlot{
			first:     {capacity: 1, remaining: 1},
			first + 1: {capacity: 2, remaining: 2},
		},
	}
	loadout.applyEvents([]flightLoadoutEvent{
		{time: 10, ref: first, model: "missile"},
		{time: 20, ref: first, reload: true},
		{time: 20, ref: first, reload: true},
		{time: 30, ref: first + 1, model: "missile"},
		{time: 40, ref: first, reload: true},
		{time: 50, ref: first + 1, reload: true},
	})
	expected := []flightLoadoutCount{{0, 3}, {10, 2}, {20, 3}, {30, 2}, {50, -1}}
	if actual := loadout.Items[0].Remaining; !reflect.DeepEqual(actual, expected) {
		t.Fatalf("got %+v, want %+v", actual, expected)
	}
	if !reflect.DeepEqual(loadout.Reloads, []uint32{20, 40, 50}) {
		t.Fatalf("unexpected reload times: %v", loadout.Reloads)
	}
}
