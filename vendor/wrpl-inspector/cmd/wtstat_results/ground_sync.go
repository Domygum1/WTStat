package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

var groundSyncHeader = []byte{0x02, 0x58, 0x74, 0xf0}

const (
	groundUnitCount = 2048
	groundStateMax  = 4096
	groundInterval  = 100
)

type groundDeltaState struct {
	sequence uint16
	data     []byte
}

// Every delta refers to one of the previous 31 sequence numbers for its unit.
type groundSyncReader struct {
	history [groundUnitCount]*[32]groundDeltaState
}

func (r *flightReader) readGround(pkt *packet.Packet) {
	if !bytes.HasPrefix(pkt.PacketPayload, groundSyncHeader) {
		return
	}
	if err := r.ground.read(pkt.PacketPayload[len(groundSyncHeader):], func(uid uint16, x, y, z float64) {
		entity, _ := r.ecs.Mgr.GetEntityByUid(int32(uid))
		owner := r.entityPlayer(entity)
		if owner == "" || !validFlightPosition(x, y, z) {
			return
		}
		track := r.tracks[entity]
		if track == nil || track.PlayerUID != owner {
			model, _ := entity.Data.GetData("unit__className")
			code, ok := model.(string)
			if !ok || !strings.HasPrefix(code, "tankModels/") {
				return
			}
			track = &flightTrack{PlayerUID: owner, Vehicle: strings.TrimPrefix(code, "tankModels/"), Ground: true}
			r.tracks[entity] = track
			r.output.Ground = append(r.output.Ground, track)
		}
		if !track.Ground || (track.Removed != 0 && pkt.CurrentTime >= track.Removed) {
			return
		}
		if n := len(track.Points); n != 0 && float64(pkt.CurrentTime) < track.Points[n-1][0]+groundInterval {
			return
		}
		track.Points = appendFlightPoint(track.Points, pkt.CurrentTime, groundMeters(x), groundMeters(y), groundMeters(z), 0)
	}); err != nil {
		r.output.GroundErrors++
	}
}

func groundMeters(value float64) float64 {
	return math.Round(value*100) / 100
}

// The ground movement block and delta layout are documented in the War Thunder
// replay notes and WrplReplayParser's GMSync format description.
func (g *groundSyncReader) read(payload []byte, emit func(uint16, float64, float64, float64)) error {
	bits, consumed := binary.Uvarint(payload)
	if consumed <= 0 || bits < 80 || bits > uint64((len(payload)-consumed)*8) {
		return fmt.Errorf("invalid ground sync header")
	}
	header := payload[consumed:]
	low, high := binary.LittleEndian.Uint16(header), binary.LittleEndian.Uint16(header[2:])
	if low > high || high > groundUnitCount {
		return fmt.Errorf("invalid ground sync unit range")
	}
	r := danet.NewBitReader(header[10 : (bits+7)/8])
	for uid := low; uid < high; uid++ {
		if r.BitOffset >= len(r.Data)*8 {
			return io.ErrUnexpectedEOF
		}
		if !groundBit(r) {
			continue
		}
		r.IgnoreBits(1)
		if groundBit(r) {
			r.IgnoreBits(4)
		}
		flagA, flagB := groundBit(r), groundBit(r)
		if flagA && flagB {
			continue
		}
		r.IgnoreBits(1)
		floatRotation := groundBit(r)
		weapons, err := r.ReadByte()
		if err != nil {
			return err
		}
		if !groundBit(r) {
			return fmt.Errorf("unsupported uncompressed ground state")
		}
		state, err := g.delta(r, uid)
		if err != nil {
			return err
		}
		if err := skipGroundSyncTail(r, weapons); err != nil {
			return err
		}
		if x, y, z, ok := groundPosition(state, floatRotation); ok {
			emit(uid, x, y, z)
		}
	}
	return nil
}

func groundBit(r *danet.BitReader) bool {
	value, _ := r.ReadBit()
	return value
}

func skipGroundSyncTail(r *danet.BitReader, weapons byte) error {
	if groundBit(r) {
		r.IgnoreBytes(16)
	}
	if groundBit(r) {
		for range weapons {
			if groundBit(r) {
				r.IgnoreBytes(9)
				count, err := r.ReadByte()
				if err != nil {
					return err
				}
				r.IgnoreBytes(2 * int(count))
			}
		}
	}
	if groundBit(r) && groundBit(r) {
		bits, err := r.ReadU32LE()
		if err != nil || r.BitOffset > len(r.Data)*8 || uint64(bits) > uint64(len(r.Data)*8-r.BitOffset) {
			return fmt.Errorf("invalid ground seeker block")
		}
		r.IgnoreBits(int(bits))
	}
	r.AlignToByteBoundary()
	if r.BitOffset > len(r.Data)*8 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (g *groundSyncReader) delta(r *danet.BitReader, uid uint16) ([]byte, error) {
	full := groundBit(r)
	distance, err := r.ReadBits(5)
	if err != nil {
		return nil, err
	}
	counter, err := r.ReadBits(13)
	if err != nil {
		return nil, err
	}
	sequence := binary.LittleEndian.Uint16(counter)
	size, err := r.ReadCompressed()
	r.AlignToByteBoundary()
	if err != nil || r.BitOffset > len(r.Data)*8 || size > groundStateMax || size > uint64((len(r.Data)*8-r.BitOffset)/8) {
		return nil, fmt.Errorf("invalid ground delta size")
	}
	payload, err := r.ReadBytes(int(size))
	if err != nil {
		return nil, err
	}
	history := g.history[uid]
	if history == nil {
		history = new([32]groundDeltaState)
		g.history[uid] = history
	}
	var state []byte
	if full {
		if distance[0] != 0 {
			return nil, fmt.Errorf("invalid full ground state")
		}
		state = bytes.Clone(payload)
	} else {
		base := (sequence - uint16(distance[0])) & 0x1fff
		previous := history[base%32]
		if previous.sequence != base || previous.data == nil {
			return nil, nil
		}
		state = expandGroundDelta(payload)
		if state == nil {
			return nil, fmt.Errorf("invalid ground delta compression")
		}
		for i := 0; i < min(len(previous.data), len(state)); i++ {
			state[i] ^= previous.data[i]
		}
	}
	history[sequence%32] = groundDeltaState{sequence, state}
	return state, nil
}

func expandGroundDelta(data []byte) []byte {
	if len(data) < 2 {
		return nil
	}
	nibbles := (len(data) - 1) * 2
	switch data[len(data)-1] {
	case 111:
		nibbles--
	case 222:
	default:
		return nil
	}
	output := make([]byte, 0, len(data)*2)
	units := 0
	write := func(value byte) {
		if units%4 == 0 {
			output = append(output, 0)
		}
		output[units/4] |= value << (2 * (units % 4))
		units++
	}
	nibble := func(i int) byte { return data[i/2] >> (4 * (i % 2)) & 15 }
	for i := 0; i < nibbles; i++ {
		value := nibble(i)
		switch value & 3 {
		case 0, 3:
			for range 3 + int(value>>2) + int(value&1)*4 {
				write(0)
			}
		case 2:
			write(value >> 2)
		case 1:
			i++
			if i == nibbles {
				return nil
			}
			next := nibble(i)
			write(value >> 2)
			write(next & 3)
			write(next >> 2)
			if value>>2 == 0 && next == 0 {
				for range 37 {
					write(0)
				}
			}
		}
		if len(output) > groundStateMax {
			return nil
		}
	}
	return output
}

func groundPosition(data []byte, floatRotation bool) (x, y, z float64, ok bool) {
	if len(data) < 2 {
		return 0, 0, 0, false
	}
	r := danet.NewBitReader(data[1:])
	if !groundBit(r) {
		return 0, 0, 0, false
	}
	if floatRotation {
		r.IgnoreBytes(16)
		if groundBit(r) {
			r.IgnoreBytes(84)
		}
	} else {
		r.IgnoreBytes(6)
	}
	r.IgnoreBits(1)
	if groundBit(r) {
		raw, err := r.ReadBytes(12)
		if err != nil {
			return 0, 0, 0, false
		}
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(raw))),
			float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[4:]))),
			float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[8:]))), true
	}
	raw, err := r.ReadBytes(8)
	if err != nil {
		return 0, 0, 0, false
	}
	a, b := binary.LittleEndian.Uint32(raw), binary.LittleEndian.Uint32(raw[4:])
	x = (float64(a>>10)*4.7683727e-7 - 1) * 36000
	y = float64((a&0x3ff)<<10|b>>22)*0.007629402 - 100
	z = (float64(b&0x3fffff)*4.7683727e-7 - 1) * 36000
	return x, y, z, true
}
