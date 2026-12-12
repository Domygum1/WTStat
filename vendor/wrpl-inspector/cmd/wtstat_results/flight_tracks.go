package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/carve"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet"
	packetcamera "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/cameraAnglesParser"
	packetecs2 "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/ecs2"
	packetfm "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/fm"
	packetkill "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/kill"
	packetslot "github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/packet/parser/slot"
)

var (
	errReplayIncomplete  = errors.New("incomplete server replay")
	errUnsupportedBattle = errors.New("playback requires an air or ground battle")
)

// Each point carries time in milliseconds, world X/Y/Z, and packed Euler angles.
type flightPoint [5]float64

// Each camera point carries time in milliseconds, yaw and pitch in centidegrees.
type flightViewPoint [3]int64

// Time in milliseconds, world quaternion scaled by 32767, then unit-relative world offset in centimeters.
type flightCameraPoint [8]int64

// A sight sample uses the camera angle layout plus its range in decimeters.
type groundAimPoint [4]int64

type flightTrack struct {
	PlayerUID              string                       `json:"uid"`
	Vehicle                string                       `json:"vehicle"`
	Ground                 bool                         `json:"ground,omitempty"`
	Points                 []flightPoint                `json:"points"`
	Destroyed              uint32                       `json:"destroyed_ms,omitempty"`
	Removed                uint32                       `json:"removed_ms,omitempty"`
	Radar                  []flightRadarSample          `json:"radar,omitempty"`
	RadarScope             []flightRadarScopeSample     `json:"radar_scope,omitempty"`
	View                   []flightViewPoint            `json:"view,omitempty"`
	Camera                 []flightCameraPoint          `json:"camera,omitempty"`
	Gun                    []flightViewPoint            `json:"gun,omitempty"`
	Aim                    []groundAimPoint             `json:"aim,omitempty"`
	Loadout                *flightLoadout               `json:"loadout,omitempty"`
	InitialCountermeasures *flightCountermeasureLoadout `json:"initial_countermeasures,omitempty"`
	countermeasuresRead    bool
}

type flightPlayer struct {
	UID     string   `json:"uid"`
	Name    string   `json:"name"`
	Team    byte     `json:"team"`
	SquadID int      `json:"squad_id,omitempty"`
	Kills   []uint32 `json:"kills_ms,omitempty"`
	Deaths  []uint32 `json:"deaths_ms,omitempty"`
}

type flightReplay struct {
	SessionID       string                 `json:"sid"`
	Map             string                 `json:"map"`
	Level           string                 `json:"level"`
	BattleGroup     string                 `json:"battle_group"`
	Duration        uint32                 `json:"duration_ms"`
	Players         []flightPlayer         `json:"players"`
	Aircraft        []*flightTrack         `json:"aircraft"`
	Ground          []*flightTrack         `json:"ground,omitempty"`
	Shells          []groundShellPoint     `json:"shells,omitempty"`
	Countermeasures []flightCountermeasure `json:"countermeasures,omitempty"`
	Stores          [][]storePoint         `json:"stores"`
	StoreInfo       []storeInfo            `json:"store_info"`
	Features        []missionFeature       `json:"features"`
	FlightErrors    int                    `json:"flight_errors"`
	GroundErrors    int                    `json:"ground_errors,omitempty"`
	StoreErrors     int                    `json:"store_errors"`
}

type flightReader struct {
	matcher         *packet.ParserMatcher
	slots           *packetslot.PacketSlotParser
	model           packetfm.PacketFlightModelParser
	tracks          map[*packetecs2.Entity]*flightTrack
	ground          groundSyncReader
	shells          groundShellReader
	mpiOwners       map[uint64]*packetecs2.Entity
	stores          map[uint32][]storeSample
	launches        map[uint32][]storeLaunch
	weapons         *flightWeapons
	radars          flightRadarCatalog
	loadouts        map[*packetecs2.Entity]map[uint32]string
	loadoutEvents   map[*packetecs2.Entity][]flightLoadoutEvent
	seenShots       map[packetecs2.EntityID]bool
	countermeasures flightCountermeasureReader
	ecs             *packetecs2.PacketECSParser
	deaths          []flightDeath
	mission         missionPositionReader
	output          *flightReplay
}

func readFlightTracks(dir, hashes string) (*flightReplay, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.wrpl"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errReplayIncomplete
	}
	for i, file := range files {
		if filepath.Base(file) != fmt.Sprintf("%04d.wrpl", i) {
			return nil, fmt.Errorf("%w: missing part %04d", errReplayIncomplete, i)
		}
	}
	data, err := os.ReadFile(hashes)
	if err != nil {
		return nil, err
	}
	components, err := packetecs2.ReadComponentHashMaps(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	ecs := packetecs2.NewPacketECSParser(*components)
	slots := &packetslot.PacketSlotParser{}
	reader := flightReader{
		matcher:       packet.NewParserMatcher([]packet.PacketParser{ecs, slots, &packetkill.PacketKillParser{ECS: &ecs.Mgr}}),
		slots:         slots,
		ecs:           ecs,
		model:         packetfm.PacketFlightModelParser{ECS: &ecs.Mgr},
		tracks:        make(map[*packetecs2.Entity]*flightTrack),
		mpiOwners:     make(map[uint64]*packetecs2.Entity),
		stores:        make(map[uint32][]storeSample),
		launches:      make(map[uint32][]storeLaunch),
		loadouts:      make(map[*packetecs2.Entity]map[uint32]string),
		loadoutEvents: make(map[*packetecs2.Entity][]flightLoadoutEvent),
		seenShots:     make(map[packetecs2.EntityID]bool),
		mission:       newMissionPositionReader(),
		output:        &flightReplay{Players: []flightPlayer{}, Aircraft: []*flightTrack{}, Stores: [][]storePoint{}, StoreInfo: []storeInfo{}},
	}
	reader.weapons = loadFlightWeapons()
	reader.radars = flightRadarCatalog{
		aircraft: make(map[string][16]*flightRadarSensor),
		sensors:  make(map[string]*flightRadarSensor),
		archive:  reader.weapons,
	}
	if reader.weapons != nil && reader.weapons.dict != nil {
		defer reader.weapons.dict.Close()
	}
	var results map[string]any
	for i, path := range files {
		results, err = reader.readPart(path, i, len(files)-1)
		if err != nil {
			return nil, err
		}
	}
	knownPlayers := make(map[string]int)
	manualSquads := manualFlightSquads(results)
	for _, p := range carve.PlayersFromResults(results) {
		if p.PlayerID == 0 || strings.HasPrefix(strings.ToLower(p.Name), "coop/bot") || (p.Team != 1 && p.Team != 2) {
			continue
		}
		uid := strconv.FormatUint(p.PlayerID, 10)
		knownPlayers[uid] = len(reader.output.Players)
		reader.output.Players = append(reader.output.Players, flightPlayer{UID: uid, Name: p.Name, Team: p.Team, SquadID: manualSquads[uid]})
	}
	for _, event := range reader.deaths {
		v, ok := knownPlayers[event.victim]
		if !ok {
			continue
		}
		victim := &reader.output.Players[v]
		victim.Deaths = append(victim.Deaths, event.time)
		if k, ok := knownPlayers[event.killer]; ok && reader.output.Players[k].Team != victim.Team {
			killer := &reader.output.Players[k]
			killer.Kills = append(killer.Kills, event.time)
		}
	}
	for entity, track := range reader.tracks {
		if track.Loadout != nil {
			track.Loadout.applyEvents(reader.loadoutEvents[entity])
		}
	}
	reader.output.Countermeasures = reader.countermeasures.finish(knownPlayers)
	for _, tracks := range []*[]*flightTrack{&reader.output.Aircraft, &reader.output.Ground} {
		*tracks = slices.DeleteFunc(*tracks, func(track *flightTrack) bool {
			_, known := knownPlayers[track.PlayerUID]
			return !known || len(track.Points) == 0
		})
	}
	for _, id := range slices.Sorted(maps.Keys(reader.stores)) {
		samples := reader.stores[id]
		if len(samples) >= 2 {
			reader.output.Stores = append(reader.output.Stores, finishStoreTrack(samples))
			info := reader.storeLaunch(id, samples[0])
			if _, ok := knownPlayers[info.Launcher]; !ok {
				info.Launcher = ""
			}
			for _, sample := range samples {
				kind := ""
				switch sample.seeker {
				case 1, 2, 3:
					kind = "radar"
				case 4:
					kind = "infrared"
				}
				if kind != "" {
					if info.Kind != "" && info.Kind != kind {
						info.Model = ""
						info.ActiveRadar = false
					}
					info.Kind = kind
					break
				}
			}
			reader.output.StoreInfo = append(reader.output.StoreInfo, info)
		}
	}
	reader.output.Features = reader.mission.features()
	slices.SortStableFunc(reader.output.Shells, func(a, b groundShellPoint) int {
		return cmp.Compare(a[0], b[0])
	})
	return reader.output, nil
}

func (r *flightReader) readPart(path string, part, last int) (map[string]any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	replay, err := wrpl.OpenReplay(file, false, true, part == last)
	if err != nil {
		return nil, fmt.Errorf("part %04d: %w", part, err)
	}
	defer replay.Close()
	if !replay.Header.IsServer() || int(replay.Header.ReplayPartNumber) != part {
		return nil, fmt.Errorf("invalid server replay part %04d", part)
	}
	sid := replay.Header.SessionHEX()
	if part == 0 {
		_, battleGroup := replayModeAndGroup(replay.Header)
		group, _ := battleGroup.(string)
		if group != "aircraft" && group != "tank" {
			return nil, errUnsupportedBattle
		}
		r.output.BattleGroup = group
		r.output.SessionID = sid
		level := strings.TrimRight(string(replay.Header.Raw_Level[:]), "\x00")
		r.output.Level = strings.TrimSuffix(filepath.Base(level), ".bin")
		r.output.Map, _ = mapName(level).(string)
		if r.output.Map == "" {
			r.output.Map = r.output.Level
		}
	} else if r.output.SessionID != sid {
		return nil, fmt.Errorf("part %04d belongs to a different replay", part)
	}
	stream := packet.NewPacketStreamReader(replay.PacketStream)
	var pkt packet.Packet
	var terminal byte = 255
	for {
		done, err := stream.ReadPacket(&pkt)
		if err != nil {
			return nil, fmt.Errorf("part %04d: reading packet %d: %w", part, pkt.Seq, err)
		}
		if done {
			break
		}
		terminal = pkt.PacketType
		r.output.Duration = max(r.output.Duration, pkt.CurrentTime)
		switch pkt.PacketType {
		case 2:
			r.readAircraft(&pkt)
		case 4:
			r.readEvents(&pkt)
			r.mission.read(&pkt)
			r.readUnitView(&pkt)
			r.readLoadoutReload(&pkt)
			if r.output.BattleGroup == "tank" {
				r.readGround(&pkt)
			}
			if isStoreSync(pkt.PacketPayload) {
				if err := readStoreSync(pkt.PacketPayload[4:], pkt.CurrentTime, r.stores); err != nil {
					r.output.StoreErrors++
				}
			}
		case 6:
			r.readEvents(&pkt)
			if r.output.BattleGroup == "tank" {
				r.readGroundShell(&pkt)
			}
		case 8:
			if r.output.BattleGroup == "tank" {
				r.shells.configure(pkt.PacketPayload)
			}
		}
		pkt.Seq++
	}
	if part < last {
		if terminal != 5 {
			return nil, fmt.Errorf("part %04d does not link to the next part", part)
		}
		return nil, nil
	}
	if terminal != 0 || len(replay.Results) == 0 {
		return nil, fmt.Errorf("%w: part %04d has no final results", errReplayIncomplete, part)
	}
	return wrpl.ParseBlk(replay.Results)
}

func (r *flightReader) readAircraft(pkt *packet.Packet) {
	frame, err := r.model.Parse2(pkt)
	if err != nil {
		r.output.FlightErrors++
	}
	for _, entry := range frame.Entries {
		// The final entry of a malformed frame may contain only a partial position.
		if err != nil && entry.BlobSize == 0 {
			continue
		}
		data, entity := entry.Data, entry.ResolvedEntity
		if data == nil || entity == nil || (data.Unk0 && data.Unk1) {
			continue
		}
		uid := r.entityPlayer(entity)
		if uid == "" {
			continue
		}
		vehicle, _ := packetecs2.GetObjectData[string](&entity.Data, "unit__className")
		if vehicle == "dummy_plane" {
			continue
		}
		track := r.tracks[entity]
		if track == nil || track.PlayerUID != uid {
			track = &flightTrack{PlayerUID: uid, Vehicle: vehicle}
			r.tracks[entity] = track
			r.output.Aircraft = append(r.output.Aircraft, track)
		}
		if track.Loadout == nil && r.weapons != nil {
			track.Loadout = r.weapons.initialLoadout(r.weaponSlots(entity, vehicle))
		}
		if !track.countermeasuresRead {
			if storage, ok := packetecs2.GetObjectData[packetecs2.UnitStorage](&entity.Data, "unit_storage__aircraft"); ok && len(storage.Raw) > 0 {
				track.InitialCountermeasures = readInitialCountermeasures(storage.Raw)
				track.countermeasuresRead = true
			}
		}
		track.Points = appendFlightPoint(track.Points, pkt.CurrentTime, float64(data.PosX), float64(data.PosY), float64(data.PosZ), data.EulerBytes)
		if r.radars.archive != nil {
			r.readAircraftRadar(track, pkt.CurrentTime, data)
		}
	}
}

func (r *flightReader) readUnitView(pkt *packet.Packet) {
	camera, err := packetcamera.ReadCameraAngles(pkt)
	if err != nil || camera == nil || (!camera.LookValid && !camera.GunValid) {
		return
	}
	_, track := r.flightUnitForMPI(camera.EID, pkt.CurrentTime)
	if track == nil {
		return
	}
	if camera.LookValid {
		track.View = appendViewPoint(track.View, pkt.CurrentTime, camera.Possible_looking_ang)
		if !track.Ground && camera.PositionValid {
			track.Camera = appendCameraPoint(track.Camera, camera)
		}
	}
	if track.Ground && camera.GunValid {
		track.Gun = appendViewPoint(track.Gun, pkt.CurrentTime, camera.Possible_gun_cirlce_ang)
	}
}

func (r *flightReader) flightUnitForMPI(eid uint64, stamp uint32) (*packetecs2.Entity, *flightTrack) {
	// The MPI ID uses a different generation encoding from ECS. The upper
	// bits index the same unit. Keep an established ID bound to its lifetime.
	index := eid >> 10
	if index > packetecs2.ENTITY_INDEX_MASK {
		return nil, nil
	}
	entity := r.ecs.Mgr.Entities[uint32(index)]
	track := r.tracks[entity]
	if track == nil || track.Removed != 0 && stamp >= track.Removed {
		return nil, nil
	}
	if known := r.mpiOwners[eid]; known != nil && known != entity {
		return nil, nil
	}
	r.mpiOwners[eid] = entity
	return entity, track
}

func appendCameraPoint(points []flightCameraPoint, camera *packetcamera.CameraAnglesData) []flightCameraPoint {
	point := flightCameraPoint{int64(camera.CurrentTime)}
	for i, value := range camera.LookRotation {
		point[i+1] = int64(math.Round(float64(value) * 32767))
	}
	for i, value := range camera.Possible_position_offset {
		point[i+5] = int64(math.Round(float64(value) * 100))
	}
	if n := len(points); n > 0 && point[0] <= points[n-1][0] {
		if point[0] == points[n-1][0] {
			points[n-1] = point
		}
		return points
	}
	return append(points, point)
}

func appendViewPoint(points []flightViewPoint, stamp uint32, pitchYaw [2]float32) []flightViewPoint {
	const centidegrees = 18000 / math.Pi
	point := flightViewPoint{int64(stamp), int64(math.Round(float64(pitchYaw[1]) * centidegrees)),
		int64(math.Round(float64(pitchYaw[0]) * centidegrees))}
	if n := len(points); n != 0 && point[0] <= points[n-1][0] {
		if point[0] == points[n-1][0] {
			points[n-1] = point
		}
		return points
	}
	return append(points, point)
}

func manualFlightSquads(results map[string]any) map[string]int {
	rows, _ := results["player"].([]any)
	if row, ok := results["player"].(map[string]any); ok {
		rows = []any{row}
	}
	squads := make(map[string]int)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if automatic, ok := row["autoSquad"].(bool); !ok || automatic {
			continue
		}
		uid, _ := row["userId"].(string)
		id, _ := row["squadId"].(int64)
		if id > 0 && uid != "" {
			squads[uid] = int(id)
		}
	}
	return squads
}

type flightDeath struct {
	time           uint32
	killer, victim string
}

type storeInfo struct {
	Launcher    string `json:"launcher_uid,omitempty"`
	Aircraft    string `json:"aircraft,omitempty"`
	Model       string `json:"model,omitempty"`
	Kind        string `json:"kind,omitempty"`
	ActiveRadar bool   `json:"active_radar,omitempty"`
}

type storeLaunch struct {
	info  storeInfo
	stamp uint32
	id    uint32
	start [3]float64
}

func (r *flightReader) slotPlayer(slot uint32) string {
	if slot < uint32(len(r.slots.Players)) {
		if player := r.slots.Players[slot]; player != nil && player.Uid.Player_id != 0 {
			return strconv.FormatUint(player.Uid.Player_id, 10)
		}
	}
	return ""
}

func (r *flightReader) entityPlayer(entity *packetecs2.Entity) string {
	if entity != nil {
		if slot, ok := packetecs2.GetObjectData[int32](&entity.Data, "unit__playerId"); ok && slot >= 0 {
			return r.slotPlayer(uint32(slot))
		}
	}
	return ""
}

func (r *flightReader) readEvents(pkt *packet.Packet) {
	r.countermeasures.readRemovals(pkt)
	remove := func(entity *packetecs2.Entity) {
		if track := r.tracks[entity]; track != nil && track.Removed == 0 {
			track.Removed = pkt.CurrentTime
		}
	}
	for _, result := range r.matcher.Match(pkt) {
		if result.Err != nil {
			continue
		}
		switch event := result.Data.(type) {
		case *packetecs2.ParsedPacketECS:
			for _, entity := range event.Removed {
				remove(entity)
			}
			for _, message := range event.Messages {
				remove(message.Replaced)
				r.readRocket(message, pkt.CurrentTime)
			}
		case packetkill.KillEntry:
			r.readDeath(event)
		}
	}
}

func (r *flightReader) readDeath(event packetkill.KillEntry) {
	if event.DestroyedWeapon != "" {
		return
	}
	track := r.tracks[event.ResolvedVictim]
	if track == nil || track.Destroyed != 0 {
		return
	}
	track.Destroyed = event.CurrentTime
	killer := r.entityPlayer(event.ResolvedKiller)
	if event.HasKillerPid {
		if slot := r.slotPlayer(event.KillerPid); killer == "" {
			killer = slot
		} else if slot != "" && slot != killer {
			killer = "" // Two player identifiers disagree.
		}
	}
	r.deaths = append(r.deaths, flightDeath{event.CurrentTime, killer, track.PlayerUID})
}

func (r *flightReader) readRocket(message *packetecs2.Message, stamp uint32) {
	rocket := message.Rocket
	if rocket == nil || rocket.OwnerEID == 0 || !validFlightPosition(rocket.Start[0], rocket.Start[1], rocket.Start[2]) {
		return
	}
	ownerID := packetecs2.EntityID(rocket.OwnerEID)
	if r.ecs.Mgr.IDs[ownerID.Index()] != ownerID {
		return
	}
	if owner, ok := r.ecs.Mgr.GetEntity(ownerID); ok {
		aircraft, _ := packetecs2.GetObjectData[string](&owner.Data, "unit__className")
		info := storeInfo{Launcher: r.entityPlayer(owner), Aircraft: aircraft}
		group := rocket.WeaponRef >> 16
		if group == 14 && info.Launcher != "" {
			r.countermeasures.add(message.EID, stamp, info.Launcher, rocket.Start)
		}
		if r.weapons != nil && (group == 3 || group == 7 || group == 8) {
			loadout := r.weaponSlots(owner, aircraft)
			info.Model, info.Kind, info.ActiveRadar = r.weapons.missile(loadout[rocket.WeaponRef])
		}
		if template := r.ecs.TemplateDefs[message.Template]; template != nil && strings.Contains(template.Name, "+arh_shell") {
			if info.Kind != "" && info.Kind != "radar" {
				info.Model = ""
			}
			// The template identifies an active seeker when the loadout is unknown.
			if info.Model == "" {
				info.ActiveRadar = true
			}
			info.Kind = "radar"
		}
		id := packetecs2.EntityID(message.EID)
		if info.Launcher != "" && (group == 3 || group == 7 || group == 8) && !r.seenShots[id] {
			r.seenShots[id] = true
			r.loadoutEvents[owner] = append(r.loadoutEvents[owner], flightLoadoutEvent{
				time: stamp, ref: rocket.WeaponRef, model: info.Model,
			})
		}
		r.launches[id.Index()] = append(r.launches[id.Index()], storeLaunch{info, stamp, uint32(id), rocket.Start})
	}
}

func (r *flightReader) storeLaunch(id uint32, first storeSample) storeInfo {
	candidates := r.launches[packetecs2.EntityID(id).Index()]
	var fallback storeInfo
	matches := 0
	for _, launch := range candidates {
		elapsed := float64(int64(first.stamp)-int64(launch.stamp)) / 1000
		if elapsed < -.25 || elapsed > 1.25 {
			continue
		}
		distance := magnitude([3]float64{first.x - launch.start[0], first.y - launch.start[1], first.z - launch.start[2]})
		if distance > 1800*math.Abs(elapsed)+100 {
			continue
		}
		if launch.id == id {
			return launch.info
		}
		// Some sync records use a different generation encoding. Require
		// a unique launch at the same index, time and position.
		fallback = launch.info
		matches++
	}
	if matches == 1 {
		return fallback
	}
	return storeInfo{}
}

func appendFlightPoint(points []flightPoint, stamp uint32, x, y, z float64, attitude uint32) []flightPoint {
	if !validFlightPosition(x, y, z) {
		return points
	}
	point := flightPoint{float64(stamp), x, y, z, float64(attitude)}
	if len(points) > 0 {
		last := &points[len(points)-1]
		if (*last)[0] > point[0] {
			return points
		}
		if (*last)[0] == point[0] {
			*last = point
			return points
		}
	}
	return append(points, point)
}

func validFlightPosition(x, y, z float64) bool {
	return math.Abs(x) <= 1e7 && math.Abs(y) <= 1e7 && math.Abs(z) <= 1e7
}
