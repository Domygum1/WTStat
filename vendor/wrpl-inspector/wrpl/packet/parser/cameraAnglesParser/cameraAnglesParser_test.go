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
	}
}
