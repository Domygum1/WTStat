package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/danet"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wrpl/idfieldserializer"
	"github.com/maxsupermanhd/wrpl-inspector/v3/wtcontent"
)

type flightWeapons struct {
	files  map[string][]byte
	names  []string
	dict   *zstd.Decoder
	blocks map[string]map[string]any
}

// The replay contains a weapon-slot reference. The optional game archive
// supplies the definitions for that slot and requires no network access.
func loadFlightWeapons() *flightWeapons {
	dir := os.Getenv("WTSTAT_GAME_DIR")
	if dir == "" {
		dir = `C:\Games\WarThunder`
	}
	data, err := os.ReadFile(filepath.Join(dir, "aces.vromfs.bin"))
	if err != nil {
		return nil
	}
	archive, err := wtcontent.ReadVROMFS(data)
	if err != nil {
		return nil
	}
	names, err := wrpl.ParseNameMap(archive.Files["\xff?nm"])
	if err != nil {
		return nil
	}
	catalog := &flightWeapons{files: archive.Files, names: names, blocks: make(map[string]map[string]any)}
	for name, contents := range archive.Files {
		if strings.HasSuffix(name, ".dict") {
			catalog.dict, _ = zstd.NewReader(nil, zstd.WithDecoderDicts(contents))
			break
		}
	}
	return catalog
}

func (c *flightWeapons) block(name string) map[string]any {
	name = strings.ToLower(name)
	if block, ok := c.blocks[name]; ok {
		return block
	}
	block, _ := wrpl.ParseBlkWithNameMap(c.blockData(name), c.names)
	c.blocks[name] = block
	return block
}

func (c *flightWeapons) blockData(name string) []byte {
	raw := c.files[strings.ToLower(name)]
	if len(raw) > 0 && raw[0] == 5 && c.dict != nil {
		raw, _ = c.dict.DecodeAll(raw[1:], []byte{3})
	}
	return raw
}

func (c *flightWeapons) loadout(aircraft string, raw []byte) map[uint32]string {
	var presetName string
	var preset map[string]any
	reader := danet.NewBitReader(raw)
	if err := idfieldserializer.DeserializeIdFieldSerializer255(reader, func(field uint16, bits uint32) error {
		switch field {
		case 8:
			name, err := reader.ReadLenStr()
			presetName = name
			return err
		case 0x40:
			start := reader.BitOffset
			size, err := reader.ReadCompressed()
			if err != nil {
				return err
			}
			if size == 0 {
				return nil
			}
			reader.IgnoreBits((8 - reader.BitOffset%8) % 8)
			remaining := int(bits) - (reader.BitOffset - start)
			if remaining < 0 || size > uint64(remaining/8) {
				return idfieldserializer.ErrSkipField
			}
			raw, err := reader.ReadBytes(int(size))
			if err == nil {
				preset, _ = wrpl.ParseBlk(raw)
			}
			return err
		default:
			return idfieldserializer.ErrSkipField
		}
	}); err != nil {
		return nil
	}
	unit := c.block("gamedata/flightmodels/" + aircraft + ".blk")
	if !strings.HasPrefix(presetName, "custom") {
		presets, _ := unit["weapon_presets"].(map[string]any)
		config := namedFlightBlock(presets["preset"], presetName)
		file, _ := config["blk"].(string)
		preset = c.block(file)
	}
	weapons := flightBlocks(preset["Weapon"])
	slots, _ := unit["WeaponSlots"].(map[string]any)
	if len(weapons) == 0 {
		return nil
	}
	if _, usesSlots := weapons[0]["slot"]; usesSlots {
		type slotWeapon struct {
			order  int64
			weapon map[string]any
		}
		var ordered []slotWeapon
		for _, selected := range weapons {
			index, hasIndex := selected["slot"].(int64)
			name, hasName := selected["preset"].(string)
			if !hasIndex || !hasName {
				return nil
			}
			var slot map[string]any
			for _, candidate := range flightBlocks(slots["WeaponSlot"]) {
				if i, ok := candidate["index"].(int64); ok && i == index {
					slot = candidate
					break
				}
			}
			definition := namedFlightBlock(slot["WeaponPreset"], name)
			if definition == nil {
				return nil
			}
			order, ok := slot["order"].(int64)
			if !ok {
				order = -1
			}
			for _, weapon := range append(flightBlocks(definition["Weapon"]), flightBlocks(definition["weapon"])...) {
				ordered = append(ordered, slotWeapon{order, weapon})
			}
		}
		slices.SortStableFunc(ordered, func(a, b slotWeapon) int { return int(a.order - b.order) })
		weapons = nil
		for _, entry := range ordered {
			weapons = append(weapons, entry.weapon)
		}
	}
	counts := map[uint32]uint32{}
	loadout := map[uint32]string{}
	for _, entry := range weapons {
		trigger, _ := entry["trigger"].(string)
		group := map[string]uint32{"rockets": 3, "atgm": 7, "agm": 7, "aam": 8}[trigger]
		if group != 0 {
			launcher, _ := entry["blk"].(string)
			loadout[group<<16|counts[group]] = launcher
			counts[group]++
		}
	}
	return loadout
}

func (c *flightWeapons) missile(launcher string) (model, kind string, activeRadar bool) {
	if launcher == "" {
		return "", "", false
	}
	definition := c.block(launcher)
	if contained, _ := definition["blk"].(string); definition["container"] == true && contained != "" {
		definition = c.block(contained)
	}
	rocket, _ := definition["rocket"].(map[string]any)
	model, _ = rocket["bulletName"].(string)
	switch rocket["guidanceType"] {
	case "optical":
		kind = "optical"
		if rocket["bulletType"] == "aam" {
			kind = "infrared"
		}
	case "radar":
		kind = "radar"
		guidance, _ := rocket["guidance"].(map[string]any)
		seeker, _ := guidance["radarSeeker"].(map[string]any)
		activeRadar = seeker["active"] == true
	}
	return model, kind, activeRadar
}

func flightBlocks(value any) []map[string]any {
	switch value := value.(type) {
	case map[string]any:
		return []map[string]any{value}
	case []any:
		var blocks []map[string]any
		for _, item := range value {
			if block, ok := item.(map[string]any); ok {
				blocks = append(blocks, block)
			}
		}
		return blocks
	default:
		return nil
	}
}

func namedFlightBlock(value any, name string) map[string]any {
	for _, block := range flightBlocks(value) {
		if block["name"] == name {
			return block
		}
	}
	return nil
}
