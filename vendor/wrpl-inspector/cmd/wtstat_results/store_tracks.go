package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
)

var storeSyncHeader = []byte{0x02, 0x58, 0x1a, 0xf1}

func isStoreSync(data []byte) bool {
	return bytes.HasPrefix(data, storeSyncHeader)
}

type storePosition struct {
	id       uint32
	x, y, z  float64
	speed    float64
	seeker   uint8
	lostFor  float64
	velocity [3]float64
	target   [3]float64
}

// Time, XYZ, speed (m/s), seeker state, loss timer (s), recorded distance (m),
// estimated load factor (g), and seeker target XYZ (zero vector when absent).
// Negative scalar values represent unavailable measurements.
type storePoint [12]float64

type storeSample struct {
	stamp uint32
	storePosition
}

// Server store sync (0xF11A) groups missile/rocket states in a bit-length-
// prefixed payload. Layout follows WrplReplayParser's WeaponSync.
func readStoreSync(data []byte, stamp uint32, tracks map[uint32][]storeSample) error {
	payload := danet.NewBitReader(data)
	size, err := payload.ReadCompressed()
	if err != nil || size > uint64(len(data)*8-payload.BitOffset) {
		return fmt.Errorf("invalid store sync length")
	}
	limit := payload.BitOffset + int(size)
	count, err := payload.ReadByte()
	if err != nil {
		return err
	}
	positions := make([]storePosition, 0, count)
	for range count {
		pos, err := readStorePosition(payload)
		if err != nil || payload.BitOffset > limit {
			return fmt.Errorf("invalid store state")
		}
		positions = append(positions, pos)
	}
	// Bombs and torpedoes are distinct record groups. The air overlay displays
	// only this first group, regardless of whether the others are populated.
	for _, pos := range positions {
		if !validFlightPosition(pos.x, pos.y, pos.z) {
			continue
		}
		samples := tracks[pos.id]
		sample := storeSample{stamp: stamp, storePosition: pos}
		if len(samples) == 0 || samples[len(samples)-1].stamp < stamp {
			tracks[pos.id] = append(samples, sample)
		} else if last := &samples[len(samples)-1]; last.stamp == stamp && (last.speed < 0 || pos.speed >= 0) {
			*last = sample
		}
	}
	return nil
}

func finishStoreTrack(samples []storeSample) []storePoint {
	points := make([]storePoint, len(samples))
	distance, velocityIndex := 0.0, 0
	for i, sample := range samples {
		overload := -1.0
		if i > 0 {
			prev := samples[i-1]
			step := magnitude([3]float64{sample.x - prev.x, sample.y - prev.y, sample.z - prev.z})
			elapsed := float64(sample.stamp-prev.stamp) / 1000
			if elapsed <= .75 && step <= 5000*elapsed {
				distance += step
			} else {
				velocityIndex = i
			}
		}
		for velocityIndex < i && sample.stamp-samples[velocityIndex].stamp > 300 {
			velocityIndex++
		}
		prior := samples[velocityIndex]
		if sample.stamp-prior.stamp >= 120 && sample.speed >= 1 && prior.speed >= 0 {
			overload = storeLoadFactor(prior, sample)
		}
		distanceReading := -1.0
		if i > 0 {
			distanceReading = math.Round(distance)
		}
		points[i] = storePoint{float64(sample.stamp), sample.x, sample.y, sample.z, sample.speed,
			float64(sample.seeker), sample.lostFor, distanceReading, overload,
			sample.target[0], sample.target[1], sample.target[2]}
	}
	return points
}

func magnitude(v [3]float64) float64 {
	return math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2])
}

func storeLoadFactor(prior, sample storeSample) float64 {
	const gravity = 9.80665
	dt := float64(sample.stamp-prior.stamp) / 1000
	direction := sample.velocity
	speed := magnitude(direction)
	for i := range direction {
		direction[i] /= speed
	}
	acceleration := [3]float64{
		(sample.velocity[0] - prior.velocity[0]) / dt,
		(sample.velocity[1]-prior.velocity[1])/dt + gravity,
		(sample.velocity[2] - prior.velocity[2]) / dt,
	}
	along := acceleration[0]*direction[0] + acceleration[1]*direction[1] + acceleration[2]*direction[2]
	for i := range acceleration {
		acceleration[i] -= along * direction[i]
	}
	return math.Round(magnitude(acceleration)*10/gravity) / 10
}

func readStorePosition(r *danet.BitReader) (storePosition, error) {
	flags, err := r.ReadBits(2)
	if err != nil {
		return storePosition{}, err
	}
	id, err := r.ReadU32LE()
	if err != nil {
		return storePosition{}, err
	}
	// The sync record writes the generation byte before the shifted entity index.
	pos := storePosition{id: (id >> 10) | ((id & 0xff) << 22), speed: -1, lostFor: -1}
	full, err := storeBit(r)
	if err != nil {
		return pos, err
	}
	if full {
		b, err := r.ReadBytes(12)
		if err != nil {
			return pos, err
		}
		pos.x = float64(math.Float32frombits(binary.LittleEndian.Uint32(b)))
		pos.y = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[4:])))
		pos.z = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[8:])))
	} else {
		b, err := r.ReadBytes(8)
		if err != nil {
			return pos, err
		}
		first, second := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
		pos.x = packedStoreAxis(first>>10, 22)
		pos.y = packedStoreAxis((first&0x3ff)<<10|second>>22, 20)
		pos.z = packedStoreAxis(second&0x3fffff, 22)
	}
	if flags[0]&1 != 0 {
		return pos, nil
	}
	// The time tick and orientation precede three signed 16-bit world velocity
	// components. Angular velocity and optional state follow.
	if _, err := r.ReadCompressed(); err != nil {
		return pos, err
	}
	r.IgnoreBytes(12)
	velocity, err := r.ReadBytes(6)
	if err != nil {
		return pos, err
	}
	vx := float64(int16(binary.LittleEndian.Uint16(velocity)))
	vy := float64(int16(binary.LittleEndian.Uint16(velocity[2:])))
	vz := float64(int16(binary.LittleEndian.Uint16(velocity[4:])))
	const velocityScale = 2000.0 / 32767
	pos.velocity = [3]float64{vx * velocityScale, vy * velocityScale, vz * velocityScale}
	pos.speed = math.Round(magnitude(pos.velocity)*10) / 10
	r.IgnoreBytes(6)
	hasState, err := storeBit(r)
	if err != nil {
		return pos, err
	}
	if hasState {
		r.IgnoreBytes(2)
	}
	timers, err := r.ReadByte()
	if err != nil {
		return pos, err
	}
	for mask := byte(1); mask <= 8; mask <<= 1 {
		if timers&mask != 0 {
			if _, err := r.ReadCompressed(); err != nil {
				return pos, err
			}
		}
	}
	if flags[0]&2 == 0 {
		loss, err := r.ReadU32LE()
		if err != nil {
			return pos, err
		}
		r.IgnoreBits(1)
		size, err := r.ReadU16LE()
		if err != nil {
			return pos, err
		}
		if int(size) > len(r.Data)*8-r.BitOffset {
			return pos, io.ErrUnexpectedEOF
		}
		pos.seeker = readSeekerState(r, size)
		if pos.seeker != 0 {
			seconds := float64(math.Float32frombits(loss))
			if seconds >= 0 && seconds < 3600 {
				pos.lostFor = math.Round(seconds*100) / 100
			}
		}
		if pos.seeker == 1 && pos.lostFor == 0 {
			pos.target = readRadarTarget(r, size)
		}
		r.IgnoreBits(int(size))
	} else {
		hasExtension, err := storeBit(r)
		if err != nil {
			return pos, err
		}
		if hasExtension {
			return pos, fmt.Errorf("unsupported store guidance extension")
		}
	}
	return pos, nil
}

func readRadarTarget(r *danet.BitReader, size uint16) [3]float64 {
	seeker := *r
	seeker.IgnoreBits(11)
	if size == 609 {
		seeker.IgnoreBits(1)
	}
	var target [3]float64
	for i := range target {
		bits, err := seeker.ReadU32LE()
		if err != nil {
			return [3]float64{}
		}
		target[i] = float64(math.Float32frombits(bits))
	}
	if !validFlightPosition(target[0], target[1], target[2]) {
		return [3]float64{}
	}
	return target
}

func readSeekerState(r *danet.BitReader, size uint16) uint8 {
	if size == 283 {
		return 4 // infrared seeker, no explicit track bit in this layout
	}
	if size != 607 && size != 609 && size != 639 && size != 641 {
		return 0
	}
	seeker := *r
	seeker.IgnoreBits(8)
	state, err := seeker.ReadBits(3)
	if err != nil {
		return 0
	}
	switch {
	case (size == 607 || size == 609) && state[0] == 7:
		return 1 // radar seeker tracking (TRK)
	case (size == 607 || size == 609) && state[0] == 1:
		return 2 // radar seeker searching; the guidance source is unknown
	case (size == 639 && state[0] == 4) || (size == 641 && (state[0] == 4 || state[0] == 5)):
		return 3 // one-sample radar transition; direction depends on the replay version
	default:
		return 0
	}
}

func packedStoreAxis(v uint32, bits uint) float64 {
	return min(1, float64(v)*math.Ldexp(1, 1-int(bits))-1) * 15000
}

func storeBit(r *danet.BitReader) (bool, error) {
	if r.BitOffset >= len(r.Data)*8 {
		return false, io.ErrUnexpectedEOF
	}
	return r.ReadBit()
}
