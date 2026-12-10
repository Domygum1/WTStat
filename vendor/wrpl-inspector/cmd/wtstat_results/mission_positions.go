package main

import (
	"bytes"
	"encoding/binary"
	"maps"
	"math"
	"slices"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/idfieldserializer"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

type missionFeature struct {
	Kind            string       `json:"kind"`
	Team            uint8        `json:"team"`
	Since           uint32       `json:"since_ms"`
	Points          [][2]float64 `json:"points"`
	EndpointHeights []float64    `json:"endpoint_heights,omitempty"`
	CenterHeight    *float64     `json:"center_height,omitempty"`
	Radius          float64      `json:"radius,omitempty"`
}

type missionArea struct {
	matrix [12]float64
	shape  uint8
	stamp  uint32
}

type missionZone struct {
	areaID uint64
	kind   string
	team   uint8
	stamp  uint32
}

type missionPositionReader struct {
	airfields map[byte]missionFeature
	areas     map[uint64]missionArea
	zones     map[byte]missionZone
}

func newMissionPositionReader() missionPositionReader {
	return missionPositionReader{
		airfields: make(map[byte]missionFeature),
		areas:     make(map[uint64]missionArea),
		zones:     make(map[byte]missionZone),
	}
}

// Read the uncompressed replica creation frames used for mission geometry.
// The creation classes and field numbers follow WrplReplayParser/mpi/Replication.cpp.
func (p *missionPositionReader) read(pkt *packet.Packet) {
	b := pkt.PacketPayload
	if len(b) < 9 || !bytes.HasPrefix(b, []byte{0x02, 0x58, 0x39, 0xd0, 0x00, 0x01, 0x00}) {
		return
	}
	const airfield, area = byte(0), byte(10)
	classes := map[byte]string{1: "bombing", 2: "capture", 4: "exit", 18: "rearm"}
	class := b[7]
	if class != airfield && class != area && classes[class] == "" {
		return
	}
	r := danet.NewBitReader(b[8:])
	fields := make(map[uint16][]byte)
	err := idfieldserializer.DeserializeIdFieldSerializer255(r, func(i uint16, bits uint32) error {
		value, err := r.ReadBits(int(bits))
		if err == nil {
			fields[i] = value
		}
		return err
	})
	if err != nil {
		return
	}
	switch class {
	case airfield:
		p.readAirfield(fields)
	case area:
		p.readArea(fields, pkt.CurrentTime)
	default:
		id, ok := missionIndex(fields[3])
		if len(fields[1]) == 1 && len(fields[2]) == 1 && ok {
			zoneID := fields[1][0]
			if _, exists := p.zones[zoneID]; !exists {
				p.zones[zoneID] = missionZone{id, classes[class], fields[2][0], pkt.CurrentTime}
			}
		}
	}
}

func (p *missionPositionReader) readAirfield(fields map[uint16][]byte) {
	if len(fields[2]) != 1 || len(fields[12]) != 12 || len(fields[13]) != 12 {
		return
	}
	// Mobile deck entries carry a parent entity and a float in place of the
	// airfield name. Their endpoints are relative to the deck.
	if len(fields[3]) > 0 && len(fields[14]) == 4 {
		return
	}
	id := fields[2][0]
	if _, exists := p.airfields[id]; exists {
		return
	}
	ends := make([][2]float64, 0, 2)
	heights := make([]float64, 0, 2)
	for _, field := range []uint16{12, 13} {
		x, y, z := missionFloat(fields[field]), missionFloat(fields[field][4:]), missionFloat(fields[field][8:])
		if !validFlightPosition(x, y, z) {
			return
		}
		ends = append(ends, [2]float64{x, z})
		heights = append(heights, y)
	}
	if ends[0] == ends[1] {
		return
	}
	team := uint8(0)
	if len(fields[16]) == 1 {
		team = fields[16][0]
	}
	kind := "airfield"
	if bytes.HasSuffix(fields[14], []byte("_reload")) {
		kind = "reload_airfield"
	}
	p.airfields[id] = missionFeature{Kind: kind, Team: team, Points: ends, EndpointHeights: heights}
}

func (p *missionPositionReader) readArea(fields map[uint16][]byte, stamp uint32) {
	id, ok := missionIndex(fields[2])
	if !ok || len(fields[3]) != 1 || len(fields[5]) != 48 {
		return
	}
	if _, exists := p.areas[id]; exists {
		return
	}
	area := missionArea{shape: fields[3][0], stamp: stamp}
	for i := range area.matrix {
		area.matrix[i] = missionFloat(fields[5][i*4:])
		if !(math.Abs(area.matrix[i]) <= 1e7) {
			return
		}
	}
	p.areas[id] = area
}

func (p *missionPositionReader) features() []missionFeature {
	features := make([]missionFeature, 0, len(p.airfields)+len(p.zones))
	for _, key := range slices.Sorted(maps.Keys(p.airfields)) {
		features = append(features, p.airfields[key])
	}
	for _, key := range slices.Sorted(maps.Keys(p.zones)) {
		zone := p.zones[key]
		area, ok := p.areas[zone.areaID]
		if !ok {
			continue
		}
		m := area.matrix
		center := [2]float64{m[9], m[11]}
		feature := missionFeature{Kind: zone.kind, Team: zone.team, Since: max(area.stamp, zone.stamp),
			Points: [][2]float64{center}, CenterHeight: &m[10]}
		xAxis, zAxis := math.Hypot(m[0], m[2]), math.Hypot(m[6], m[8])
		if area.shape == 0 && xAxis > 0 && math.Abs(xAxis-zAxis) < xAxis*0.02 {
			feature.Radius = xAxis
		} else if area.shape == 1 && xAxis > 0 && zAxis > 0 {
			feature.Points = feature.Points[:0]
			for _, sign := range [...][2]float64{{-0.5, -0.5}, {0.5, -0.5}, {0.5, 0.5}, {-0.5, 0.5}} {
				feature.Points = append(feature.Points, [2]float64{center[0] + sign[0]*m[0] + sign[1]*m[6], center[1] + sign[0]*m[2] + sign[1]*m[8]})
			}
		}
		features = append(features, feature)
	}
	return features
}

func missionFloat(b []byte) float64 {
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
}

func missionIndex(b []byte) (uint64, bool) {
	r := danet.NewBitReader(b)
	id, err := r.ReadCompressed()
	return id, err == nil && r.BitOffset == len(b)*8
}
