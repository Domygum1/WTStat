package main

import (
	"cmp"
	"encoding/binary"
	"maps"
	"slices"
	"strings"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/idfieldserializer"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
	packetecs2 "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/ecs2"
)

type flightLoadout struct {
	Items   []flightLoadoutItem `json:"items"`
	Shots   []flightLoadoutShot `json:"shots,omitempty"`
	Reloads []uint32            `json:"reloads_ms,omitempty"`
	slots   map[uint32]*flightLoadoutSlot
}

type flightCountermeasureLoadout struct {
	Flares int `json:"flares"`
	Chaff  int `json:"chaff"`
}

func readInitialCountermeasures(raw []byte) *flightCountermeasureLoadout {
	var counts *flightCountermeasureLoadout
	reader := danet.NewBitReader(raw)
	err := idfieldserializer.DeserializeIdFieldSerializer255(reader, func(field uint16, size uint32) error {
		if field == 0x33 {
			data, err := reader.ReadBits(int(size))
			if err != nil {
				return err
			}
			counts = readCountermeasureCounts(data)
			return nil
		}
		return idfieldserializer.ErrSkipField
	})
	if err != nil {
		return nil
	}
	return counts
}

func readCountermeasureCounts(data []byte) *flightCountermeasureLoadout {
	// Aircraft storage field 0x33 starts with a bit length and a list of
	// launcher names, selected ammunition, and initial quantities.
	bits, header := binary.Uvarint(data)
	if header <= 0 || bits != uint64(len(data)-header)*8 {
		return nil
	}
	reader := danet.NewBitReader(data[header:])
	entries, err := reader.ReadByte()
	if err != nil {
		return nil
	}
	var counts flightCountermeasureLoadout
	hasCountermeasures := false
	for range entries {
		launcher, err := reader.ReadLenStr()
		if err != nil {
			return nil
		}
		ammo, err := reader.ReadLenStr()
		if err != nil {
			return nil
		}
		count, err := reader.ReadU16LE()
		if err != nil {
			return nil
		}
		if _, err := reader.ReadByte(); err != nil {
			return nil
		}
		if !strings.HasPrefix(launcher, "countermeasure_") {
			continue
		}
		hasCountermeasures = true
		switch {
		case strings.Contains(ammo, "_chaff"), ammo == "" && strings.Contains(launcher, "_only_chaff"):
			counts.Chaff += int(count)
		case strings.Contains(ammo, "_flare"), ammo == "" && strings.Contains(launcher, "_split_"):
			// The default round of a split flare/chaff dispenser is a flare.
			counts.Flares += int(count)
		case count != 0:
			return nil
		}
	}
	if !hasCountermeasures {
		return nil
	}
	return &counts
}

type flightLoadoutItem struct {
	Group     uint32               `json:"group"`
	Model     string               `json:"model,omitempty"`
	Count     int                  `json:"count,omitempty"`
	Remaining []flightLoadoutCount `json:"remaining"`
}

type flightLoadoutCount struct {
	Time  uint32 `json:"time_ms"`
	Count int    `json:"count"` // -1 if any launcher in this item has an unknown count
}

type flightLoadoutSlot struct {
	item      int
	capacity  int
	remaining int
}

type flightLoadoutEvent struct {
	time   uint32
	ref    uint32
	model  string
	reload bool
}

type flightLoadoutShot struct {
	Time  uint32 `json:"time_ms"`
	Group uint32 `json:"group"`
	Model string `json:"model,omitempty"`
}

func (r *flightReader) weaponSlots(entity *packetecs2.Entity, aircraft string) map[uint32]string {
	if loadout, ok := r.loadouts[entity]; ok {
		return loadout
	}
	if storage, ok := packetecs2.GetObjectData[packetecs2.UnitStorage](&entity.Data, "unit_storage__aircraft"); ok {
		loadout := r.weapons.loadout(aircraft, storage.Raw)
		r.loadouts[entity] = loadout
		return loadout
	}
	return nil
}

func (c *flightWeapons) initialLoadout(slots map[uint32]string) *flightLoadout {
	if len(slots) == 0 {
		return nil
	}
	loadout := &flightLoadout{slots: make(map[uint32]*flightLoadoutSlot, len(slots))}
	type itemKey struct {
		group uint32
		model string
	}
	indices := make(map[itemKey]int)
	for _, ref := range slices.Sorted(maps.Keys(slots)) {
		launcher := slots[ref]
		model, _, _ := c.missile(launcher)
		if model == "" && launcher == "" {
			// Empty presets do not create a launcher.
			continue
		}
		group := ref >> 16
		count := 0
		if model != "" {
			count = 1
			outer := c.block(launcher)
			if amount, ok := outer["bullets"].(int64); ok && amount > 0 && amount <= 256 {
				count = int(amount)
			}
		}
		key := itemKey{group, model}
		index, found := indices[key]
		if !found {
			index = len(loadout.Items)
			indices[key] = index
			loadout.Items = append(loadout.Items, flightLoadoutItem{Group: group, Model: model})
		}
		loadout.Items[index].Count += count
		loadout.slots[ref] = &flightLoadoutSlot{item: index, capacity: count, remaining: count}
	}
	if len(loadout.Items) == 0 {
		return nil
	}
	return loadout
}

func (loadout *flightLoadout) applyEvents(events []flightLoadoutEvent) {
	for i := range loadout.Items {
		count := loadout.Items[i].Count
		if loadout.Items[i].Model == "" {
			count = -1
		}
		loadout.Items[i].Remaining = []flightLoadoutCount{{Count: count}}
	}

	slices.SortStableFunc(events, func(a, b flightLoadoutEvent) int { return cmp.Compare(a.time, b.time) })
	for _, event := range events {
		slot := loadout.slots[event.ref]
		group := event.ref >> 16
		if event.reload {
			if slot == nil || slot.capacity == 0 {
				continue
			}
			switch {
			case slot.capacity == 1:
				slot.remaining = 1
			case slot.remaining != slot.capacity:
				// This message identifies a launcher, without a quantity for a rack of multiple rounds.
				slot.remaining = -1
			}
			if n := len(loadout.Reloads); n == 0 || loadout.Reloads[n-1] != event.time {
				loadout.Reloads = append(loadout.Reloads, event.time)
			}
		} else {
			loadout.Shots = append(loadout.Shots, flightLoadoutShot{Time: event.time, Group: group, Model: event.model})
			if slot == nil || event.model == "" || event.model != loadout.Items[slot.item].Model {
				// A model/slot mismatch can indicate that the replay's weapon ordering differs from the catalog.
				for ref, other := range loadout.slots {
					if ref>>16 == group {
						other.remaining = -1
					}
				}
			} else if slot.remaining > 0 {
				slot.remaining--
			} else {
				slot.remaining = -1
			}
		}
		loadout.recordCounts(event.time, group)
	}
}

func (loadout *flightLoadout) recordCounts(stamp, group uint32) {
	for i := range loadout.Items {
		if loadout.Items[i].Group != group || loadout.Items[i].Model == "" {
			continue
		}
		count := 0
		for _, slot := range loadout.slots {
			if slot.item != i {
				continue
			}
			if slot.remaining < 0 {
				count = -1
				break
			}
			count += slot.remaining
		}
		item := &loadout.Items[i]
		last := &item.Remaining[len(item.Remaining)-1]
		if last.Time == stamp {
			last.Count = count
		} else if last.Count != count {
			item.Remaining = append(item.Remaining, flightLoadoutCount{Time: stamp, Count: count})
		}
	}
}

func readLauncherReload(body []byte) (eid uint64, ref uint32, ok bool) {
	if len(body) < 7 || body[0] != 0xff || (body[1] != 0x0f && body[1] != 0x07) {
		return 0, 0, false
	}
	reader := danet.NewBitReader(body[2:])
	eid, err := reader.ReadCompressed()
	if err != nil {
		return 0, 0, false
	}
	offset := 2 + reader.BitOffset/8
	if len(body) < offset+2 || binary.LittleEndian.Uint16(body[offset:]) != 0xd046 {
		return 0, 0, false
	}
	reader.IgnoreBytes(2)
	var group, index uint16
	var seen uint8
	err = idfieldserializer.DeserializeIdFieldSerializer32(reader, func(field uint8, size uint32) error {
		if size != 16 || (field != 1 && field != 2) {
			return idfieldserializer.ErrSkipField
		}
		value, err := reader.ReadU16LE()
		if err != nil {
			return err
		}
		seen |= 1 << field
		if field == 1 {
			group = value
		} else {
			index = value
		}
		return nil
	})
	if err != nil || seen != 0b110 || (group != 3 && group != 7 && group != 8) {
		return 0, 0, false
	}
	return eid, uint32(group)<<16 | uint32(index), true
}

func (r *flightReader) readLoadoutReload(pkt *packet.Packet) {
	eid, ref, ok := readLauncherReload(pkt.PacketPayload)
	if !ok {
		return
	}
	entity, track := r.flightUnitForMPI(eid, pkt.CurrentTime)
	if track == nil || track.Ground {
		return
	}
	r.loadoutEvents[entity] = append(r.loadoutEvents[entity], flightLoadoutEvent{
		time: pkt.CurrentTime, ref: ref, reload: true,
	})
}
