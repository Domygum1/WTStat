"""Export WTStat terrain grids from local Dagor level files."""

import argparse
from dataclasses import dataclass
import json
import math
from pathlib import Path
import struct
import subprocess
from tempfile import TemporaryDirectory

try:
    from .flight_landmesh import LandMesh
    from .flight_map_texture import export_map_texture
except ImportError:
    from flight_landmesh import LandMesh
    from flight_map_texture import export_map_texture


@dataclass(frozen=True)
class Heightmap:
    width: int
    height: int
    x0: float
    z0: float
    cell: float
    base: float
    scale: float
    side: int
    info: bytes
    deltas: bytes

    def quantized(self, column, row):
        column, row = min(column, self.width - 1), min(row, self.height - 1)
        bx, cx = divmod(column, self.side)
        bz, cz = divmod(row, self.side)
        block = bz * (self.width // self.side) + bx
        minimum, span = struct.unpack_from("<HH", self.info, 4 * block)
        if not span:
            return minimum
        start = block * self.side**2
        value = sum(self.deltas[start : start + cz * self.side + cx + 1]) & 255
        return minimum + (value * span + 127) // 255

    def world_height(self, x, z):
        col, row = (x - self.x0) / self.cell, (z - self.z0) / self.cell
        if not (0 <= col <= self.width and 0 <= row <= self.height):
            raise ValueError("position outside the heightmap")
        i, j = int(col), int(row)
        u, v = col - i, row - j
        lo = (1 - u) * self.quantized(i, j) + u * self.quantized(i + 1, j)
        hi = (1 - u) * self.quantized(i, j + 1) + u * self.quantized(i + 1, j + 1)
        return self.base + self.scale * ((1 - v) * lo + v * hi) / 65535


def level_block(data, target):
    if data[:8] != b"DBLD3x64":
        raise ValueError("expected a DBLD3x64 level")
    pos = 12
    while pos + 8 <= len(data):
        size, tag = struct.unpack_from("<I4s", data, pos)
        stop = pos + 4 + (size & 0x3FFFFFFF)
        if not pos + 8 <= stop <= len(data):
            raise ValueError("invalid DBLD block length")
        if tag == target:
            return data[pos + 8 : stop]
        if tag == b"\0END":
            break
        pos = stop
    return None


def hm2_payload(data):
    payload = level_block(data, b"\0HM2")
    if payload is None:
        raise ValueError("level does not contain an HM2 heightmap")
    return payload


def decompress_oodle(ooz, payload, expected, scratch):
    source, target = scratch / "chunk.ooz", scratch / "chunk.raw"
    source.write_bytes(struct.pack("<Q", expected) + payload)
    subprocess.run([str(ooz), "-d", "-f", str(source), str(target)], check=True, capture_output=True)
    result = target.read_bytes()
    if len(result) != expected:
        raise ValueError("incorrect Oodle decompressed size")
    return result


def read_heightmap(level, ooz):
    return decode_heightmap(hm2_payload(level.read_bytes()), ooz)


def decode_heightmap(data, ooz):
    if len(data) < 48:
        raise ValueError("truncated HM2 header")
    cell, base, scale, x0, z0, packed_w, packed_h, *_, options = struct.unpack_from("<5f2I4iI", data)
    version, width, height = packed_w >> 24, packed_w & 0xFFFFFF, packed_h & 0x7FFFFFFF
    shift, sub_shift, chunk_size = options & 255, (options >> 8) & 15, options & ~0xFFF
    if (version != 2 or not (1 <= shift <= 5 and 1 <= sub_shift <= 8)
            or not (0 < width <= 4096 and 0 < height <= 4096)
            or width % (1 << shift) or height % (1 << shift)
            or not all(math.isfinite(x) for x in (cell, base, scale, x0, z0))
            or not (cell > 0 and scale > 0)):
        raise ValueError("unsupported HM2 grid")
    side = 1 << shift
    block_count = (width // side) * (height // side)
    info_size, delta_size = 4 * block_count, width * height
    hierarchy = max(width, height) >> (sub_shift + 1)
    range_size = 0
    while hierarchy:
        range_size += 16 * hierarchy**2
        hierarchy //= 2
    if chunk_size:
        expected = [info_size + range_size]
        expected += [min(delta_size - start, chunk_size) for start in range(0, delta_size, chunk_size)]
    else:
        expected = [((info_size + delta_size + 15) & ~15) + range_size]
    decoded = []
    pos = 48
    with TemporaryDirectory(prefix="wtstat-hm2-") as scratch:
        for expanded in expected:
            if pos + 4 > len(data):
                raise ValueError("missing HM2 compressed chunk")
            packed, = struct.unpack_from("<I", data, pos)
            stop = pos + 4 + (packed & 0x3FFFFFFF)
            if not pos + 4 < stop <= len(data) or packed >> 30 != 2:
                raise ValueError("expected a complete Oodle HM2 chunk")
            decoded.append(decompress_oodle(ooz, data[pos + 4 : stop], expanded, Path(scratch)))
            pos = stop
    if any(data[pos:]):
        raise ValueError("unexpected data after HM2 chunks")
    info = decoded[0][:info_size]
    deltas = b"".join(decoded[1:]) if chunk_size else decoded[0][info_size : info_size + delta_size]
    return Heightmap(width, height, x0, z0, cell, base, scale, side, info, deltas)


def export_grid(heightmap, destination, step):
    if step < 1 or heightmap.width % step or heightmap.height % step:
        raise ValueError("sampling step must divide both native grid dimensions")
    width, height = heightmap.width // step + 1, heightmap.height // step + 1
    if not 2 <= width <= 1025 or not 2 <= height <= 1025:
        raise ValueError("exported grid must be between 2 and 1025 samples on each axis")
    data = bytearray(struct.pack("<4sII5f", b"WTH1", width, height, heightmap.x0, heightmap.z0,
                                 heightmap.cell * step, heightmap.base, heightmap.scale))
    # The inclusive final row and column extend the final native height to the map edge.
    for row in range(height):
        data.extend(struct.pack(f"<{width}H", *(heightmap.quantized(x * step, row * step) for x in range(width))))
    write_grid(destination, data)
    return width, height


def write_grid(destination, data):
    destination.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(dir=destination.parent) as scratch:
        temporary = Path(scratch) / destination.name
        temporary.write_bytes(data)
        temporary.replace(destination)


def prepare_terrain(level, bounds, ooz, native_step):
    data = level.read_bytes()
    hm2 = level_block(data, b"\0HM2")
    if hm2:
        try:
            source = decode_heightmap(hm2, ooz)
            extent = (source.x0, source.z0, source.x0 + source.width * source.cell, source.z0 + source.height * source.cell)
            if math.dist(bounds, extent) < .01:
                return "HM2", source, native_step
        except (ValueError, struct.error, subprocess.CalledProcessError):
            if level_block(data, b"lmap") is None:
                raise
    landmesh = level_block(data, b"lmap")
    if landmesh is None:
        raise ValueError("no heightmap or LandMesh covers the registered map")
    with TemporaryDirectory(prefix="wtstat-landmesh-") as scratch:
        source = LandMesh(landmesh, lambda payload, size: decompress_oodle(ooz, payload, size, Path(scratch)))
    if any(bounds[i] < source.bounds[i] or bounds[i+2] > source.bounds[i+2] for i in (0, 1)):
        raise ValueError("registered map extends beyond the LandMesh")
    return "LandMesh", source, None


def export_landmesh(mesh, bounds, destination):
    span_x, span_z = bounds[2] - bounds[0], bounds[3] - bounds[1]
    spacing = max(span_x, span_z) / 512
    intervals = [round(side / spacing) for side in (span_x, span_z)]
    if any(abs(side - spacing * count) > .01 for side, count in zip((span_x, span_z), intervals)):
        raise ValueError("map extent does not fit a square terrain sample")
    width, height = (count + 1 for count in intervals)
    heights = mesh.raster(bounds, width, height, spacing)
    base, high = min(heights), max(heights)
    scale = max(high - base, .001)
    values = [round((y - base) * 65535 / scale) for y in heights]
    header = struct.pack("<4sII5f", b"WTH1", width, height, bounds[0], bounds[1], spacing, base, scale)
    write_grid(destination, header + struct.pack(f"<{width * height}H", *values))
    return width, height


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("level", type=Path, help="a level file or the local War Thunder levels directory")
    parser.add_argument("--ooz", required=True, type=Path, help="path to the ooz decoder executable")
    parser.add_argument("--step", type=int, default=8, help="number of native samples per exported interval")
    parser.add_argument("--include", nargs="*", default=[], help="additional registered level names in directory mode")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    catalog = json.loads((root / "static" / "flight_map_bounds.json").read_text(encoding="utf-8"))
    bounds = catalog["maps"]
    cache = root / "cache" / "flight_maps"
    ooz = args.ooz.resolve()
    paths = [args.level]
    if args.level.is_dir():
        paths = sorted(path for path in args.level.glob("*.bin") if path.stem in bounds and
                       (not path.stem.startswith(("avg_", "avn_")) or path.stem in args.include))
    maps = [(level, name) for level in paths for name in (level.stem, f"{level.stem}_tankmap") if name in bounds]
    if not maps:
        print(f"{args.level.name}: no calibrated map bounds")
    for level, name in maps:
        destination = cache / f"{name}.wth"
        image = destination.with_suffix(".webp")
        if name in catalog.get("local_images_only", ()) and not image.is_file():
            try:
                cache.mkdir(parents=True, exist_ok=True)
                with TemporaryDirectory(dir=cache) as tmp:
                    scratch = Path(tmp)
                    temporary = scratch / image.name
                    asset = name if name.endswith("_tankmap") else f"{name}_map"
                    export_map_texture(level.resolve().parent.parent, asset, temporary,
                                       lambda payload, size: decompress_oodle(ooz, payload, size, scratch))
                    temporary.replace(image)
            except ImportError:
                print(f"{name}: install Pillow to export the matching map image")
            except (ValueError, OSError, struct.error, subprocess.CalledProcessError) as error:
                reason = f"Oodle exit code {error.returncode}" if isinstance(error, subprocess.CalledProcessError) else error
                print(f"{name}: map image unavailable ({reason})")
        try:
            method, source, native_step = prepare_terrain(level, bounds[name], ooz, args.step)
            if method == "HM2":
                columns, rows = export_grid(source, destination, native_step)
            else:
                columns, rows = export_landmesh(source, bounds[name], destination)
            print(f"{name}: {method}, {columns}x{rows}")
        except (ValueError, OSError, struct.error, subprocess.CalledProcessError) as error:
            if len(maps) == 1:
                raise
            reason = f"Oodle exit code {error.returncode}" if isinstance(error, subprocess.CalledProcessError) else error
            print(f"{name}: {reason}")
