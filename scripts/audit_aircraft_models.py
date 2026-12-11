"""Match the Air RB batch to model names in a local War Thunder install."""
from __future__ import annotations

import argparse
import csv
import struct
from collections import defaultdict
from pathlib import Path

from aircraft_models import MIN_AIRCRAFT_RB

ROOT = Path(__file__).resolve().parents[1]
DYNAMIC_MODEL_CLASS = 0xB4B7D9C4

# These replay IDs have a different `model` value in aces.vromfs.bin.
MODEL_ALIASES = {
    "ef_2000_fgr4": "typhoon_fgr4",
    "ef_2000_typhoon_aesa": "typhoon_aesa",
    "ef_2000a": "f_2000a",
    "ef_2000a_aesa": "f_2000a_aesa",
    "f_2a": "f2a",
    "rafale_eg_greece": "rafale_c_f3",
    "rafale_m_f3r": "rafale_m_f3_r",
    "saab_jas39c_south_africa": "saab_jas39c",
    "saab_jas39c_thailand": "saab_jas39c_hungary",
}


def model_names(pack):
    """Read GRP2 names and class IDs. The model payloads are left unread."""
    with pack.open("rb") as source:
        header = source.read(64)
        if len(header) < 64 or header[:4] != b"GRP2":
            raise ValueError("unsupported GRP header")
        names_at, name_count = struct.unpack_from("<II", header, 16)
        entries_at, entry_count = struct.unpack_from("<II", header, 32)
        names_end = names_at + 4 * name_count
        entries_end = entries_at + 12 * entry_count
        end = max(names_end, entries_end)
        if not 64 <= names_at <= names_end <= entries_at <= end <= 8 * 1024 * 1024:
            raise ValueError("invalid GRP table bounds")
        tables = header + source.read(end - len(header))
        if len(tables) != end:
            raise ValueError("truncated GRP tables")

    for kind, _, index, _ in struct.iter_unpack("<IIHH", tables[entries_at:entries_end]):
        if kind != DYNAMIC_MODEL_CLASS or index >= name_count:
            continue
        start, = struct.unpack_from("<i", tables, names_at + 4 * index)
        stop = tables.find(b"\0", start, names_at) if 64 <= start < names_at else -1
        if stop > start >= 64:
            yield tables[start:stop].decode("ascii", errors="replace")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("game_dir", type=Path)
    parser.add_argument("--output", type=Path, default=ROOT / "cache/aircraft_models/audit.csv")
    args = parser.parse_args()
    game_dir = args.game_dir.resolve()
    base = game_dir / "content/base/res"
    if not base.is_dir():
        parser.error(f"Game resource directory missing: {base}")

    with (ROOT / "data/wiki_vehicles.csv").open(encoding="utf-8-sig", newline="") as source:
        batch = [row for row in csv.DictReader(source)
                 if row["category"] == "aviation" and float(row["br_rb"] or 0) >= MIN_AIRCRAFT_RB]
    indexes = defaultdict(list)
    skipped = 0
    for folder in (base, game_dir / "content.hq/uhq_aircraft/res"):
        for pack in sorted(folder.rglob("*.grp")):
            try:
                for name in model_names(pack):
                    indexes[name].append(pack.relative_to(game_dir).as_posix())
            except (OSError, ValueError):
                skipped += 1

    result = []
    for row in batch:
        code = row["vehicle_id"]
        name = MODEL_ALIASES.get(code, code)
        resource = name if name in indexes or f"{name}_model" not in indexes else f"{name}_model"
        paths = indexes.get(resource, ())
        match = ("exact" if code == name else "game_alias") if paths else "missing"
        result.append((code, row["name"], row["br_rb"], resource, match, " | ".join(paths)))

    args.output.parent.mkdir(parents=True, exist_ok=True)
    with args.output.open("w", encoding="utf-8-sig", newline="") as destination:
        writer = csv.writer(destination)
        writer.writerow(("vehicle_id", "name", "air_rb", "resource", "match", "packs"))
        writer.writerows(result)
    exact = sum(row[4] == "exact" for row in result)
    alias = sum(row[4] == "game_alias" for row in result)
    distinct = len({row[3] for row in result if row[5]})
    print(f"Matched {exact + alias}/{len(result)} aircraft ({exact} exact, {alias} aliases, {distinct} distinct resources)")
    print(f"Skipped {skipped} unreadable or unsupported packages. Report: {args.output}")


if __name__ == "__main__":
    main()
