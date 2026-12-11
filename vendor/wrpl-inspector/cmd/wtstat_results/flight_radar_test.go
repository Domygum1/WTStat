package main

import (
	"reflect"
	"testing"
)

func TestRadarModeUsesPatternAndTransceiver(t *testing.T) {
	sensor := &flightRadarSensor{
		radarTransceivers: []bool{true, false},
		patterns:          []flightRadarMode{0, radarSingleTarget, radarTrackWhileScan},
	}
	for _, check := range []struct {
		packed uint16
		want   flightRadarMode
	}{{0, 0}, {0x10, radarSingleTarget}, {0x20, radarTrackWhileScan}, {0x11, 0}, {0x20f, 0}, {0x3f0, 0}} {
		if got := sensor.mode(check.packed); got != check.want {
			t.Errorf("state %#x mapped to %d, want %d", check.packed, got, check.want)
		}
	}
}

func TestRadarSamplesExpireAndChangeAtPacketTime(t *testing.T) {
	track := &flightTrack{}
	recordRadarSample(track, flightRadarSample{Since: 100, TWS: []string{"target"}})
	recordRadarSample(track, flightRadarSample{Since: 225, TWS: []string{"target"}})
	recordRadarSample(track, flightRadarSample{Since: 350, TWS: []string{"target"}, TWSSelected: []string{"target"}})
	recordRadarSample(track, flightRadarSample{Since: 600, Lock: "target"})
	recordRadarSample(track, flightRadarSample{Since: 850})
	recordRadarSample(track, flightRadarSample{Since: 1100, TWS: []string{"target"}})
	recordRadarSample(track, flightRadarSample{Since: 2100, Lock: "target"})
	want := []flightRadarSample{
		{Since: 100, Until: 350, TWS: []string{"target"}},
		{Since: 350, Until: 600, TWS: []string{"target"}, TWSSelected: []string{"target"}},
		{Since: 600, Until: 850, Lock: "target"},
		{Since: 1100, Until: 1850, TWS: []string{"target"}},
		{Since: 2100, Until: 2850, Lock: "target"},
	}
	if !reflect.DeepEqual(track.Radar, want) {
		t.Fatalf("radar samples = %#v, want %#v", track.Radar, want)
	}
}

func TestRadarScopeKeepsSearchAndExpiresAcrossGaps(t *testing.T) {
	track := &flightTrack{}
	recordRadarScope(track, flightRadarScopeSample{Since: 100, Mode: "search"})
	recordRadarScope(track, flightRadarScopeSample{Since: 350, Mode: "search"})
	recordRadarScope(track, flightRadarScopeSample{Since: 600, Mode: "search", Contacts: []string{"target"}})
	recordRadarScope(track, flightRadarScopeSample{Since: 850, Mode: "tws", Contacts: []string{"target"}})
	recordRadarScope(track, flightRadarScopeSample{Since: 850, Mode: "stt"})
	recordRadarScope(track, flightRadarScopeSample{Since: 1800, Mode: "search"})
	recordRadarScope(track, flightRadarScopeSample{Since: 2000})
	want := []flightRadarScopeSample{
		{Since: 100, Until: 600, Mode: "search"},
		{Since: 600, Until: 850, Mode: "search", Contacts: []string{"target"}},
		{Since: 850, Until: 1600, Mode: "stt"},
		{Since: 1800, Until: 2000, Mode: "search"},
	}
	if !reflect.DeepEqual(track.RadarScope, want) {
		t.Fatalf("radar scope samples = %#v, want %#v", track.RadarScope, want)
	}
}
