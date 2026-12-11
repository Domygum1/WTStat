package main

import (
	"slices"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl"
	packetfm "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/fm"
)

type flightRadarSample struct {
	Since       uint32   `json:"since_ms"`
	Until       uint32   `json:"until_ms"`
	Lock        string   `json:"lock,omitempty"`
	TWS         []string `json:"tws,omitempty"`
	TWSSelected []string `json:"tws_selected,omitempty"`
}

type flightRadarScopeSample struct {
	Since    uint32   `json:"since_ms"`
	Until    uint32   `json:"until_ms"`
	Mode     string   `json:"mode"`
	Contacts []string `json:"contacts,omitempty"`
}

type flightRadarMode uint8

const (
	radarSearch flightRadarMode = iota + 1
	radarTrackWhileScan
	radarSingleTarget
	maxRadarSampleAge = 750
)

func radarModeName(mode flightRadarMode) string {
	switch mode {
	case radarSearch:
		return "search"
	case radarTrackWhileScan:
		return "tws"
	case radarSingleTarget:
		return "stt"
	default:
		return ""
	}
}

type flightRadarSensor struct {
	radarTransceivers []bool
	patterns          []flightRadarMode
}

func (sensor *flightRadarSensor) mode(packed uint16) flightRadarMode {
	if sensor == nil {
		return 0
	}
	transceiver, pattern := int(packed&15), int((packed>>4)&63)
	if transceiver == 15 || transceiver >= len(sensor.radarTransceivers) || !sensor.radarTransceivers[transceiver] ||
		pattern == 63 || pattern >= len(sensor.patterns) {
		return 0
	}
	return sensor.patterns[pattern]
}

type flightRadarCatalog struct {
	aircraft map[string][16]*flightRadarSensor
	sensors  map[string]*flightRadarSensor
	archive  *flightWeapons
}

func (c *flightRadarCatalog) aircraftSensors(vehicle string) [16]*flightRadarSensor {
	if sensors, ok := c.aircraft[vehicle]; ok {
		return sensors
	}
	unit := c.archive.block("gamedata/flightmodels/" + vehicle + ".blk")
	section, _ := unit["sensors"].(map[string]any)
	var sensors [16]*flightRadarSensor
	for i, entry := range flightBlocks(section["sensor"]) {
		if i >= len(sensors) {
			break
		}
		if filename, ok := entry["blk"].(string); ok {
			sensors[i] = c.sensorDefinition(filename)
		}
	}
	c.aircraft[vehicle] = sensors
	return sensors
}

func (c *flightRadarCatalog) sensorDefinition(file string) *flightRadarSensor {
	if sensor, ok := c.sensors[file]; ok {
		return sensor
	}
	c.sensors[file] = nil
	def, order, err := wrpl.ParseBlkWithNameMapAndOrder(c.archive.blockData(file), c.archive.names)
	if err != nil || def["type"] != "radar" {
		return nil
	}
	patterns, _ := def["scanPatterns"].(map[string]any)
	transceivers, _ := def["transivers"].(map[string]any)
	sensor := &flightRadarSensor{
		radarTransceivers: make([]bool, len(order["transivers"])),
		patterns:          make([]flightRadarMode, len(order["scanPatterns"])),
	}
	for i, name := range order["transivers"] {
		if block, ok := transceivers[name].(map[string]any); ok {
			visibility := block["visibilityType"]
			sensor.radarTransceivers[i] = visibility == nil || visibility == "radar"
		}
	}
	for i, name := range order["scanPatterns"] {
		block, _ := patterns[name].(map[string]any)
		switch {
		case block["type"] == "no":
			sensor.patterns[i] = radarSingleTarget
		case block["tws"] == true:
			sensor.patterns[i] = radarTrackWhileScan
		case block["type"] == "pyramide" || block["type"] == "cone" || block["type"] == "cylinder":
			sensor.patterns[i] = radarSearch
		}
	}
	c.sensors[file] = sensor
	return sensor
}

func (r *flightReader) readAircraftRadar(track *flightTrack, stamp uint32, data *packetfm.FMData) {
	sensors := r.radars.aircraftSensors(track.Vehicle)
	var sttContacts, twsContacts []uint32
	var tws []string
	hasSTT, hasTWS := false, false
	var scopeMode flightRadarMode
	var scopeContacts []uint32
	for _, sensor := range data.SensorsData {
		if !sensor.FirstBool || sensor.Data1 == nil || !sensor.Data1.Unk0 || sensor.SensorType>>4 != 1 {
			continue
		}
		mode := sensors[sensor.SensorType&15].mode(sensor.Data1.Unk1)
		// Prefer the radar in the most specific mode if multiple are active.
		if mode > scopeMode {
			scopeMode, scopeContacts = mode, sensor.Unk2
		}
		switch mode {
		case radarSingleTarget:
			hasSTT = true
			sttContacts = append(sttContacts, sensor.Unk2...)
		case radarTrackWhileScan:
			hasTWS = true
			twsContacts = append(twsContacts, sensor.Unk2...)
			for _, contact := range sensor.Unk2 {
				if uid := r.radarTarget(track, contact, stamp); uid != "" {
					tws = append(tws, uid)
				}
			}
		}
	}
	var locks, selected []string
	for _, target := range data.TargetsData {
		if target.Unk0 != 6 || !target.Unk18 {
			continue
		}
		// Assign the designation to a sensor using the recorded entity ID.
		// A radar scan and another sensor's lock can coexist.
		inSTT := hasSTT && ((!hasTWS && len(sttContacts) == 0) || slices.Contains(sttContacts, target.Unk19))
		inTWS := slices.Contains(twsContacts, target.Unk19)
		if !inSTT && !inTWS {
			continue
		}
		uid := r.radarTarget(track, target.Unk19, stamp)
		if uid == "" {
			continue
		}
		if inSTT {
			if !slices.Contains(locks, uid) {
				locks = append(locks, uid)
			}
		} else {
			selected = append(selected, uid)
		}
	}
	slices.Sort(tws)
	slices.Sort(selected)
	sample := flightRadarSample{Since: stamp, TWS: slices.Compact(tws), TWSSelected: slices.Compact(selected)}
	if len(locks) == 1 {
		sample.Lock = locks[0]
	}
	recordRadarSample(track, sample)
	var scope flightRadarScopeSample
	scope.Since, scope.Mode = stamp, radarModeName(scopeMode)
	for _, contact := range scopeContacts {
		if uid := r.radarTarget(track, contact, stamp); uid != "" {
			scope.Contacts = append(scope.Contacts, uid)
		}
	}
	slices.Sort(scope.Contacts)
	scope.Contacts = slices.Compact(scope.Contacts)
	recordRadarScope(track, scope)
}

func (r *flightReader) radarTarget(source *flightTrack, contact uint32, stamp uint32) string {
	if contact>>16 != 0xffff || uint16(contact) >= 0x7ff {
		return ""
	}
	entity, _ := r.ecs.Mgr.GetEntityByUid(int32(uint16(contact)))
	target := r.tracks[entity]
	if target == nil || target.Ground || target.PlayerUID == source.PlayerUID ||
		(target.Destroyed != 0 && target.Destroyed <= stamp) || (target.Removed != 0 && target.Removed <= stamp) {
		return ""
	}
	return target.PlayerUID
}

func recordRadarSample(track *flightTrack, sample flightRadarSample) {
	// Aircraft sync normally arrives every 250 ms. A gap must not keep a
	// stale lock displayed indefinitely when the next state is missing.
	stamp := sample.Since
	sample.Until = stamp + maxRadarSampleAge
	if len(track.Radar) != 0 {
		last := &track.Radar[len(track.Radar)-1]
		if stamp < last.Since {
			return
		}
		if stamp <= last.Until {
			if last.Lock == sample.Lock && slices.Equal(last.TWS, sample.TWS) && slices.Equal(last.TWSSelected, sample.TWSSelected) {
				last.Until = sample.Until
				return
			}
			if stamp == last.Since {
				track.Radar = track.Radar[:len(track.Radar)-1]
			} else {
				last.Until = stamp
			}
		}
	}
	if sample.Lock != "" || len(sample.TWS) != 0 {
		track.Radar = append(track.Radar, sample)
	}
}

func recordRadarScope(track *flightTrack, sample flightRadarScopeSample) {
	if n := len(track.RadarScope); n > 0 {
		last := &track.RadarScope[n-1]
		if sample.Since < last.Since {
			return
		}
		if sample.Since <= last.Until {
			if last.Mode == sample.Mode && slices.Equal(last.Contacts, sample.Contacts) {
				last.Until = sample.Since + maxRadarSampleAge
				return
			}
			if sample.Since == last.Since {
				track.RadarScope = track.RadarScope[:n-1]
			} else {
				last.Until = sample.Since
			}
		}
	}
	if sample.Mode != "" {
		sample.Until = sample.Since + maxRadarSampleAge
		track.RadarScope = append(track.RadarScope, sample)
	}
}
