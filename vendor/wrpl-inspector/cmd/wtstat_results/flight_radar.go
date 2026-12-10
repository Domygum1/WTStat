package main

import (
	"slices"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl"
	packetfm "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/fm"
)

type flightRadarSample struct {
	Since uint32   `json:"since_ms"`
	Until uint32   `json:"until_ms"`
	Lock  string   `json:"lock,omitempty"`
	TWS   []string `json:"tws,omitempty"`
}

type flightRadarMode uint8

const (
	radarSingleTarget   flightRadarMode = 1
	radarTrackWhileScan flightRadarMode = 2
)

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
		}
	}
	c.sensors[file] = sensor
	return sensor
}

func (r *flightReader) readAircraftRadar(track *flightTrack, stamp uint32, data *packetfm.FMData) {
	sensors := r.radars.aircraftSensors(track.Vehicle)
	var sttContacts []uint32
	var tws []string
	hasSTT, hasTWS := false, false
	for _, sensor := range data.SensorsData {
		if !sensor.FirstBool || sensor.Data1 == nil || !sensor.Data1.Unk0 || sensor.SensorType>>4 != 1 {
			continue
		}
		switch sensors[sensor.SensorType&15].mode(sensor.Data1.Unk1) {
		case radarSingleTarget:
			hasSTT = true
			sttContacts = append(sttContacts, sensor.Unk2...)
		case radarTrackWhileScan:
			hasTWS = true
			for _, contact := range sensor.Unk2 {
				if uid := r.radarTarget(track, contact, stamp); uid != "" {
					tws = append(tws, uid)
				}
			}
		}
	}
	lock := ""
	if hasSTT {
		for _, target := range data.TargetsData {
			if target.Unk0 != 6 || !target.Unk18 {
				continue
			}
			// A TWS designation can coexist with another sensor's lock.
			if (hasTWS || len(sttContacts) != 0) && !slices.Contains(sttContacts, target.Unk19) {
				continue
			}
			if uid := r.radarTarget(track, target.Unk19, stamp); uid != "" {
				if lock != "" && lock != uid {
					lock = ""
					break
				}
				lock = uid
			}
		}
	}
	slices.Sort(tws)
	recordRadarSample(track, stamp, lock, slices.Compact(tws))
}

func (r *flightReader) radarTarget(source *flightTrack, contact uint32, stamp uint32) string {
	if contact>>16 != 0xffff || uint16(contact) >= 0x7ff {
		return ""
	}
	entity, _ := r.ecs.Mgr.GetEntityByUid(int32(uint16(contact)))
	target := r.aircraft[entity]
	if target == nil || target.PlayerUID == source.PlayerUID ||
		(target.Destroyed != 0 && target.Destroyed <= stamp) || (target.Removed != 0 && target.Removed <= stamp) {
		return ""
	}
	return target.PlayerUID
}

func recordRadarSample(track *flightTrack, stamp uint32, lock string, tws []string) {
	// Aircraft sync normally arrives every 250 ms. A gap must not keep a
	// stale lock displayed indefinitely when the next state is missing.
	const maxAge = 750
	if len(track.Radar) != 0 {
		last := &track.Radar[len(track.Radar)-1]
		if stamp < last.Since {
			return
		}
		if stamp <= last.Until {
			if last.Lock == lock && slices.Equal(last.TWS, tws) {
				last.Until = stamp + maxAge
				return
			}
			if stamp == last.Since {
				track.Radar = track.Radar[:len(track.Radar)-1]
			} else {
				last.Until = stamp
			}
		}
	}
	if lock != "" || len(tws) != 0 {
		track.Radar = append(track.Radar, flightRadarSample{stamp, stamp + maxAge, lock, tws})
	}
}
