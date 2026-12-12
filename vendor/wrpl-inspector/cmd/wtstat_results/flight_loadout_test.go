package main

import (
	"encoding/binary"
	"reflect"
	"testing"
)

func TestReadCountermeasureCounts(t *testing.T) {
	type entry struct {
		launcher, ammo string
		count          uint16
	}
	encode := func(entries ...entry) []byte {
		payload := []byte{byte(len(entries))}
		for _, item := range entries {
			payload = append(payload, byte(len(item.launcher)))
			payload = append(payload, item.launcher...)
			payload = append(payload, byte(len(item.ammo)))
			payload = append(payload, item.ammo...)
			payload = binary.LittleEndian.AppendUint16(payload, item.count)
			payload = append(payload, 0)
		}
		return append(binary.AppendUvarint(nil, uint64(len(payload)*8)), payload...)
	}
	const split = "countermeasure_large_split_launcher_jet"
	mixed := encode(
		entry{split, "", 7},
		entry{split, "countermeasures_launcher_chaff_large", 15},
		entry{"countermeasure_split_launcher_jet_maw_bol_pod", "maw_countermeasures_launcher_chaff", 260},
		entry{"cannonM61A1", "", 510},
	)
	chaffOnly := encode(entry{"countermeasure_split_launcher_jet_only_chaff_large", "", 36})
	for _, tc := range []struct {
		name string
		data []byte
		want *flightCountermeasureLoadout
	}{
		{"mixed dispensers", mixed, &flightCountermeasureLoadout{Flares: 7, Chaff: 275}},
		{"zero flares", chaffOnly, &flightCountermeasureLoadout{Chaff: 36}},
		{"unknown round", encode(entry{split, "unknown_ammo", 5}), nil},
		{"truncated storage", mixed[:len(mixed)-1], nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readCountermeasureCounts(tc.data); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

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
