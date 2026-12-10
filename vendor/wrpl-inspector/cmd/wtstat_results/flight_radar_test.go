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
	recordRadarSample(track, 100, "", []string{"target"})
	recordRadarSample(track, 350, "", []string{"target"})
	recordRadarSample(track, 600, "target", nil)
	recordRadarSample(track, 850, "", nil)
	recordRadarSample(track, 1100, "", []string{"target"})
	recordRadarSample(track, 2100, "target", nil)
	want := []flightRadarSample{
		{100, 600, "", []string{"target"}},
		{600, 850, "target", nil},
		{1100, 1850, "", []string{"target"}},
		{2100, 2850, "target", nil},
	}
	if !reflect.DeepEqual(track.Radar, want) {
		t.Fatalf("radar samples = %#v, want %#v", track.Radar, want)
	}
}
