package main

import (
	"cmp"
	"slices"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

type flightCountermeasure struct {
	Start    uint32     `json:"time_ms"`
	End      uint32     `json:"end_ms"`
	Owner    string     `json:"uid"`
	Kind     string     `json:"kind"`
	Position [3]float64 `json:"position"`
}

type flightCountermeasureReader struct {
	active map[uint64]int
	items  []flightCountermeasure
}

func (r *flightCountermeasureReader) add(id uint64, time uint32, owner string, position [3]float64) {
	if _, alreadyActive := r.active[id]; alreadyActive {
		return
	}
	if r.active == nil {
		r.active = make(map[uint64]int)
	}
	r.active[id] = len(r.items)
	r.items = append(r.items, flightCountermeasure{Start: time, Owner: owner, Position: position})
}

func (r *flightCountermeasureReader) readRemovals(pkt *packet.Packet) {
	if pkt.PacketType != 6 || len(pkt.PacketPayload) < 2 || pkt.PacketPayload[0] != 0x26 || len(r.active) == 0 {
		return
	}
	reader := danet.NewBitReader(pkt.PacketPayload[1:])
	count, err := reader.ReadByte()
	if err != nil {
		return
	}
	for range int(count) + 1 {
		id, err := packet.ReadEID(reader)
		if err != nil {
			return
		}
		if index, ok := r.active[id]; ok && pkt.CurrentTime > r.items[index].Start {
			r.items[index].End = pkt.CurrentTime
			delete(r.active, id)
		}
	}
}

func countermeasureKind(lifetime uint32) string {
	switch {
	case lifetime >= 1650 && lifetime <= 2150, lifetime >= 4100 && lifetime <= 4800:
		return "flare"
	case lifetime >= 14600 && lifetime <= 15400, lifetime >= 19600 && lifetime <= 20400:
		return "chaff"
	default:
		return ""
	}
}

func (r *flightCountermeasureReader) finish(knownPlayers map[string]int) []flightCountermeasure {
	var points []flightCountermeasure
	for _, item := range r.items {
		if _, known := knownPlayers[item.Owner]; !known || item.End <= item.Start {
			continue
		}
		// Mixed dispensers share a weapon reference. Use the separate expiry
		// ranges of flares and chaff, leaving atypical lifetimes unclassified.
		if item.Kind = countermeasureKind(item.End - item.Start); item.Kind != "" {
			points = append(points, item)
		}
	}
	slices.SortStableFunc(points, func(a, b flightCountermeasure) int { return cmp.Compare(a.Start, b.Start) })
	return points
}
