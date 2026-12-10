package packetcameraangles

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

func TestReadCameraAnglesWithVariableObjectIDs(t *testing.T) {
	for _, eid := range []uint64{1514497, 24376321} {
		payload := binary.AppendUvarint([]byte{0xff, 0x07}, eid)
		// UnitCamera followed by field 1, a quaternion facing world +X.
		payload = append(payload, 0xcc, 0xf0, 19, 0, 1<<1)
		half := float32(math.Sqrt(0.5))
		for _, value := range [4]float32{0, half, 0, half} {
			payload = binary.LittleEndian.AppendUint32(payload, math.Float32bits(value))
		}
		payload = append(payload, 0xe0) // 3-bit size selector for 128 bits.
		sample, err := ReadCameraAngles(&packet.Packet{PacketType: 4, CurrentTime: 1000, PacketPayload: payload})
		if err != nil || sample == nil || !sample.LookValid || sample.EID != eid || sample.CurrentTime != 1000 {
			t.Fatalf("camera ID %d: sample=%+v err=%v", eid, sample, err)
		}
		pitch, yaw := sample.Possible_looking_ang[0], sample.Possible_looking_ang[1]
		if math.Abs(float64(yaw)-math.Pi/2) > 1e-6 || pitch != 0 {
			t.Errorf("camera ID %d: pitch=%f yaw=%f", eid, pitch, yaw)
		}
		if sample.PositionValid || sample.LookRotation != [4]float32{0, half, 0, half} {
			t.Errorf("camera ID %d: unexpected pose %+v", eid, sample)
		}
	}
}

func TestReadCameraAnglesOffset(t *testing.T) {
	for _, offset := range [][3]float32{{-18, 3, 4}, {860, 2, 0}} {
		payload := binary.AppendUvarint([]byte{0xff, 0x07}, 1514497)
		payload = append(payload, 0xcc, 0xf0, 31, 0, (1<<1)|(1<<2))
		for _, value := range [7]float32{0, 0, 0, 1, offset[0], offset[1], offset[2]} {
			payload = binary.LittleEndian.AppendUint32(payload, math.Float32bits(value))
		}
		payload = append(payload, 0xf8) // Size selectors 7 and 6 for 128 and 96 bits.
		sample, err := ReadCameraAngles(&packet.Packet{PacketType: 4, PacketPayload: payload})
		if err != nil || sample == nil || !sample.LookValid {
			t.Fatalf("camera: sample=%+v err=%v", sample, err)
		}
		if sample.Possible_position_offset != offset || sample.PositionValid != (offset[0] == -18) {
			t.Errorf("offset %v: unexpected pose %+v", offset, sample)
		}
	}
}
