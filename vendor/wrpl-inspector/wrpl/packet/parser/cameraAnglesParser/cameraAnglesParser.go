package packetcameraangles

import (
	"encoding/binary"
	"math"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/idfieldserializer"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
)

type CameraAnglesData struct {
	CurrentTime              uint32
	EID                      uint64
	LookValid                bool
	PositionValid            bool
	GunValid                 bool
	LookRotation             [4]float32 // X, Y, Z, W in world coordinates
	Possible_looking_ang     [2]float32 // pitch, yaw
	Possible_position_offset [3]float32
	Possible_gun_cirlce_ang  [2]float32 // pitch, yaw

	Some_val        uint8
	Some_magnitutde float32
	Some_eid        uint64
}

type PacketCameraAnglesParser struct {
	Data map[uint64][]CameraAnglesData
}

func (p *PacketCameraAnglesParser) Name() string {
	return "cameraangles"
}

func (p *PacketCameraAnglesParser) ParsesMatching() map[byte][][]packet.ParsingCondition {
	return map[byte][][]packet.ParsingCondition{
		4: {{
			packet.NewParsingCondition(0, 0xff),
			packet.NewParsingCondition(1, 0x0f),
			packet.NewParsingCondition(5, 0xcc),
			packet.NewParsingCondition(6, 0xf0),
		}, {
			packet.NewParsingCondition(0, 0xff),
			packet.NewParsingCondition(1, 0x07),
			packet.NewParsingCondition(5, 0xcc),
			packet.NewParsingCondition(6, 0xf0),
		}},
		//  0 1 2 3 4 5 6 7 8 9 a
		// ^ff0f......ccf03400fe01
	}
}

func vectorAngles(x, y, z float32) (pitch float32, yaw float32) {
	pitch = float32(math.Atan2(float64(-y), math.Sqrt(float64(x*x+z*z))))
	yaw = float32(math.Atan2(float64(x), float64(z)))
	return pitch, yaw
}

func (p *PacketCameraAnglesParser) Parse(pk *packet.Packet) (any, error) {
	parsed, err := ReadCameraAngles(pk)
	if parsed == nil || err != nil {
		return nil, err
	}
	if p.Data == nil {
		p.Data = make(map[uint64][]CameraAnglesData)
	}
	p.Data[parsed.EID] = append(p.Data[parsed.EID], *parsed)
	return *parsed, nil
}

// ReadCameraAngles decodes an MPI UnitCamera message. The method ID follows
// a variable-length extended object ID.
func ReadCameraAngles(pk *packet.Packet) (*CameraAnglesData, error) {
	b := pk.PacketPayload
	if pk.PacketType != 4 || len(b) < 7 || b[0] != 0xff || (b[1] != 0x0f && b[1] != 0x07) {
		return nil, nil
	}
	r := danet.NewBitReader(b[2:])
	eid, err := r.ReadCompressed()
	offset := r.BitOffset/8 + 2
	if err != nil || offset+2 > len(b) || b[offset] != 0xcc || b[offset+1] != 0xf0 {
		return nil, nil
	}
	parsed := CameraAnglesData{CurrentTime: pk.CurrentTime, EID: eid}
	var case_1 [4]float32
	var case_2 [3]float32
	var case_3 [3]float32
	var case_5_some_float float32
	var case_6_some_bool bool
	var hasOffset bool
	r.IgnoreBytes(2)
	err = idfieldserializer.DeserializeIdFieldSerializer32(r, func(fieldNum uint8, bits uint32) error {
		switch fieldNum {
		case 1:
			if bits != 128 {
				return idfieldserializer.ErrSkipField
			}
			return binary.Read(r, binary.LittleEndian, &case_1)
		case 2:
			if bits != 96 {
				return idfieldserializer.ErrSkipField
			}
			hasOffset = true
			return binary.Read(r, binary.LittleEndian, &case_2)
		case 3:
			if bits != 96 {
				return idfieldserializer.ErrSkipField
			}
			return binary.Read(r, binary.LittleEndian, &case_3)
		case 4:
			return binary.Read(r, binary.LittleEndian, &parsed.Some_val)
		case 5:
			return binary.Read(r, binary.LittleEndian, &case_5_some_float)
		case 6:
			return r.ReadBoolInto(&case_6_some_bool)
		case 7:
			parsed.Some_eid, err = packet.ReadEID(r)
			return err
		default:
			return idfieldserializer.ErrSkipField
		}
	})
	if err != nil {
		return nil, err
	}
	x, y, z, w := float64(case_1[0]), float64(case_1[1]), float64(case_1[2]), float64(case_1[3])
	lengthSquared := x*x + y*y + z*z + w*w
	if lengthSquared > 0 && !math.IsInf(lengthSquared, 0) {
		// Rotate the camera's forward axis (+Z) by the recorded quaternion.
		pitch, yaw := vectorAngles(float32(2*(w*y+z*x)/lengthSquared),
			float32(2*(y*z-w*x)/lengthSquared), float32(2*(z*z+w*w)/lengthSquared-1))
		parsed.Possible_looking_ang = [2]float32{pitch, yaw}
		length := math.Sqrt(lengthSquared)
		parsed.LookRotation = [4]float32{float32(x / length), float32(y / length), float32(z / length), float32(w / length)}
		parsed.LookValid = true
	}
	if !case_6_some_bool {
		parsed.Possible_position_offset = case_2
		// A unit-relative offset is small. Reject non-finite or world-space positions.
		parsed.PositionValid = hasOffset && math.Hypot(math.Hypot(float64(case_2[0]), float64(case_2[1])), float64(case_2[2])) <= 250
	}
	parsed.Some_magnitutde = 0.001
	if 0.001 < case_5_some_float {
		if case_5_some_float < 100.0 {
			parsed.Some_magnitutde = case_5_some_float
		} else {
			parsed.Some_magnitutde = 100.0
		}
	}
	sqrt_2 := math.Sqrt(float64(case_3[0]*case_3[0] + case_3[1]*case_3[1] + case_3[2]*case_3[2]))
	if sqrt_2 > 0 && !math.IsInf(sqrt_2, 0) {
		normalized := 1 / sqrt_2
		gun_pitch, gun_yaw := vectorAngles(case_3[0]*float32(normalized), case_3[1]*float32(normalized), case_3[2]*float32(normalized))
		parsed.Possible_gun_cirlce_ang[0] = gun_pitch
		parsed.Possible_gun_cirlce_ang[1] = gun_yaw
		parsed.GunValid = true
	}
	return &parsed, nil
}
