package main

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

const spawnBulletMessage = 0x9503de54

// The replay records a muzzle position and initial velocity for each decoded
// ground shot. Ordinary shells do not have a stream of in-flight samples.
type groundShellPoint [7]float64

type groundShellReader struct {
	messageWidth int
	spawnClass   int
	seen         map[groundShellPoint]bool
}

func (r *groundShellReader) configure(payload []byte) {
	r.messageWidth = 0
	if len(payload) < 4 {
		return
	}
	count := int(binary.LittleEndian.Uint16(payload))
	if len(payload) != 4+4*count {
		return
	}
	client := int(binary.LittleEndian.Uint16(payload[2+4*count:]))
	if client >= count {
		return
	}
	classes := make([]uint32, 0, count-client)
	for i := client; i < count; i++ {
		classes = append(classes, binary.LittleEndian.Uint32(payload[2+4*i:]))
	}
	slices.Sort(classes)
	index, ok := slices.BinarySearch(classes, uint32(spawnBulletMessage))
	width := bits.Len(uint(max(client, len(classes))))
	if ok && width < 8 {
		r.messageWidth, r.spawnClass = width, index
	}
}

func (r *flightReader) readGroundShell(pkt *packet.Packet) {
	reader := &r.shells
	if reader.messageWidth == 0 || len(pkt.PacketPayload) < 4 || pkt.PacketPayload[0] != 0x20 {
		return
	}
	message := danet.NewBitReader(pkt.PacketPayload[1:])
	if _, err := packet.ReadEID(message); err != nil {
		return
	}
	kind, err := message.ReadByte()
	if err != nil || int(kind>>(8-reader.messageWidth)) != reader.spawnClass {
		return
	}
	payload := message.Data[message.BitOffset/8:]
	if len(payload) < 46 {
		return
	}

	var launch groundShellPoint
	found := false
	// The two observed message variants use the same six packed floats,
	// followed by trailers with one byte of difference.
	for _, trailing := range []int{277, 285} {
		raw := danet.NewBitReader(payload)
		raw.BitOffset = len(payload)*8 - trailing
		data, err := raw.ReadBytes(24)
		if err != nil {
			continue
		}
		candidate := groundShellPoint{float64(pkt.CurrentTime)}
		for i := 1; i < len(candidate); i++ {
			candidate[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(data[(i-1)*4:])))
		}
		if !validFlightPosition(candidate[1], candidate[2], candidate[3]) {
			continue
		}
		speed := math.Hypot(math.Hypot(candidate[4], candidate[5]), candidate[6])
		if !(speed >= 90 && speed <= 2400) || !r.nearGroundMuzzle(candidate) {
			continue
		}
		if found && launch != candidate {
			return
		}
		launch, found = candidate, true
	}
	if !found || reader.seen[launch] {
		return
	}
	if reader.seen == nil {
		reader.seen = make(map[groundShellPoint]bool)
	}
	reader.seen[launch] = true
	for i := 1; i < len(launch); i++ {
		launch[i] = groundMeters(launch[i])
	}
	r.output.Shells = append(r.output.Shells, launch)
}

func (r *flightReader) nearGroundMuzzle(shot groundShellPoint) bool {
	for _, track := range r.output.Ground {
		if len(track.Points) == 0 || (track.Removed != 0 && float64(track.Removed) <= shot[0]) ||
			(track.Destroyed != 0 && float64(track.Destroyed) <= shot[0]) {
			continue
		}
		prev := track.Points[len(track.Points)-1]
		if shot[0]-prev[0] < 0 || shot[0]-prev[0] > 280 {
			continue
		}
		dx, dy, dz := shot[1]-prev[1], shot[2]-prev[2], shot[3]-prev[3]
		if dx*dx+dy*dy+dz*dz <= 100 {
			return true
		}
	}
	return false
}
