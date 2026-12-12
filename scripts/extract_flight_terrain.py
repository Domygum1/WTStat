"""Export WTStat terrain grids from local Dagor level files."""

import argparse
from concurrent.futures import ProcessPoolExecutor
from dataclasses import dataclass
import json
import math
from pathlib import Path
import struct
import subprocess
from tempfile import TemporaryDirectory

try:
    from .flight_landmesh import LandMesh, fill_mesh_edges
    from .flight_map_texture import export_map_texture
except ImportError:
    from flight_landmesh import LandMesh, fill_mesh_edges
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
    if ooz is None:
        raise ValueError("missing Oodle decoder")
    source, target = scratch / "chunk.ooz", scratch / "chunk.raw"
    source.write_bytes(struct.pack("<Q", expected) + payload)
    subprocess.run([str(ooz), "-d", "-f", str(source), str(target)], check=True, capture_output=True,
                   timeout=30, creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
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


def hm2_window(heightmap, bounds):
    offsets = tuple((edge - origin) / heightmap.cell for edge, origin in
                    zip(bounds, (heightmap.x0, heightmap.z0, heightmap.x0, heightmap.z0)))
    x0, z0, x1, z1 = (round(offset) for offset in offsets)
    if (any(abs(a - b) * heightmap.cell > .01 for a, b in zip(offsets, (x0, z0, x1, z1)))
            or not (0 <= x0 < x1 <= heightmap.width and 0 <= z0 < z1 <= heightmap.height)):
        return None
    return x0, z0, x1, z1


def export_grid(heightmap, destination, step, bounds=None):
    if bounds is None:
        bounds = (heightmap.x0, heightmap.z0, heightmap.x0 + heightmap.width * heightmap.cell,
                  heightmap.z0 + heightmap.height * heightmap.cell)
    window = hm2_window(heightmap, bounds)
    if window is None:
        raise ValueError("map extent is not aligned to native HM2 samples")
    x0, z0, x1, z1 = window
    if step < 1 or (x1 - x0) % step or (z1 - z0) % step:
        raise ValueError("sampling step must divide both native grid dimensions")
    width, height = (x1 - x0) // step + 1, (z1 - z0) // step + 1
    if not 2 <= width <= 1025 or not 2 <= height <= 1025:
        raise ValueError("exported grid must be between 2 and 1025 samples on each axis")
    data = bytearray(struct.pack("<4sII5f", b"WTH1", width, height, bounds[0], bounds[1],
                                 heightmap.cell * step, heightmap.base, heightmap.scale))
    # The inclusive final row and column extend the final native height to the map edge.
    for row in range(z0, z1 + 1, step):
        data.extend(struct.pack(f"<{width}H", *(heightmap.quantized(x, row) for x in range(x0, x1 + 1, step))))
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
            if window := hm2_window(source, bounds):
                width, height = window[2] - window[0], window[3] - window[1]
                min_step = math.ceil(max(width, height) / 1024)
                steps = [step for step in range(min_step, math.gcd(width, height) + 1)
                         if width % step == 0 and height % step == 0]
                if steps:
                    return "HM2", source, min(steps, key=lambda step: abs(step - native_step))
        except (ValueError, struct.error, subprocess.SubprocessError):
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


def terrain_grid(bounds):
    span_x, span_z = bounds[2] - bounds[0], bounds[3] - bounds[1]
    longest = max(span_x, span_z)
    columns = max(1, round(512 * span_x / longest))
    rows = max(1, round(512 * span_z / longest))
    return columns + 1, rows + 1, span_x / columns, span_z / rows


def export_heights(heights, bounds, width, height, step_x, step_z, destination):
    base, high = min(heights), max(heights)
    scale = max(high - base, .001)
    values = [round((y - base) * 65535 / scale) for y in heights]
    magic = b"WTH1" if step_x == step_z else b"WTH2"
    header = struct.pack("<4sII5f", magic, width, height, bounds[0], bounds[1], step_x, base, scale)
    if magic == b"WTH2":
        header += struct.pack("<f", step_z)
    write_grid(destination, header + struct.pack(f"<{width * height}H", *values))
    return width, height


def export_landmesh(mesh, bounds, destination):
    width, height, step_x, step_z = terrain_grid(bounds)
    heights = mesh.raster(bounds, width, height, step_x, step_z)
    return export_heights(heights, bounds, width, height, step_x, step_z, destination)


def raster_axis(start, count, spacing, origin, cell, samples):
    for index in range(count):
        coordinate = min(samples - 1, max(0, (start + index * spacing - origin) / cell))
        lower = int(coordinate)
        yield lower, min(lower + 1, samples - 1), coordinate - lower


def export_raster(unpack, level, bounds, destination, method):
    from PIL import Image

    width, height, step_x, step_z = terrain_grid(bounds)
    with TemporaryDirectory(prefix="wtstat-raster-") as scratch:
        raster = Path(scratch) / "height.png"
        process = subprocess.run([str(unpack), "level", str(level.resolve()), "--terrain", method,
                                  "--heightmap", str(raster)], capture_output=True, text=True,
                                 errors="replace", timeout=150,
                                 creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
        if process.returncode:
            detail = next((line for line in reversed(process.stderr.splitlines()) if line.strip()), "")
            raise ValueError(detail or f"wt-unpack exit code {process.returncode}")
        metadata = json.loads(raster.with_suffix(".json").read_text(encoding="utf-8"))
        origin_x, origin_z = metadata["origin_x"], metadata["origin_z"]
        cell = metadata["cell_size"]
        base, high = metadata["height_min"], metadata["height_max"]
        coverage = metadata["covered_fraction"]
        if not (all(math.isfinite(value) for value in (origin_x, origin_z, cell, base, high, coverage))
                and cell > 0 and high > base and 0 < coverage <= 1):
            raise ValueError("invalid height raster metadata")
        with Image.open(raster) as source:
            sw, sh = source.size
            if (source.mode not in ("I", "I;16") or (sw, sh) != (metadata["width"], metadata["height"])):
                raise ValueError("unexpected height raster format")
            if not (origin_x - .01 <= bounds[0] < bounds[2] <= origin_x + sw * cell + .01
                    and origin_z - .01 <= bounds[1] < bounds[3] <= origin_z + sh * cell + .01):
                raise ValueError("registered map extends beyond the height raster")
            pixels = source.load()
            xs = list(raster_axis(bounds[0], width, step_x, origin_x, cell, sw))
            heights = []
            for top, bottom, v in raster_axis(bounds[1], height, step_z, origin_z, cell, sh):
                for left, right, u in xs:
                    samples = ((pixels[left, top], (1 - u) * (1 - v)), (pixels[right, top], u * (1 - v)),
                               (pixels[left, bottom], (1 - u) * v), (pixels[right, bottom], u * v))
                    if coverage < 1:
                        # The exporter uses zero for holes as well as at the global minimum.
                        samples = tuple((value, weight) for value, weight in samples if value)
                    weight = sum(weight for _, weight in samples)
                    value = sum(value * weight for value, weight in samples) / weight if weight else -math.inf
                    heights.append(base + value * (high - base) / 65535)
    if coverage < 1:
        fill_mesh_edges(heights, width, height)
    return export_heights(heights, bounds, width, height, step_x, step_z, destination)


def map_image_path(cache, name):
    return cache / (f"{name}.tactical.webp" if name.endswith("_tankmap") else f"{name}.webp")


def export_level(task):
    level, name, bounds, asset, reference, cache, ooz, unpack, step, images_only, missing_only, refresh_images = task
    destination = cache / f"{name}.wth"
    image = map_image_path(cache, name)
    messages = []
    if refresh_images or not image.is_file():
        try:
            with TemporaryDirectory(dir=cache) as tmp:
                scratch = Path(tmp)
                temporary = scratch / image.name
                width, height = export_map_texture(
                    level.resolve().parent.parent, asset, temporary,
                    lambda payload, size: decompress_oodle(ooz, payload, size, scratch), reference,
                    tactical=name.endswith("_tankmap"),
                )
                temporary.replace(image)
                messages.append(f"{name}: map image {width}x{height}")
        except ImportError:
            messages.append(f"{name}: install Pillow to export the matching map image")
        except (ValueError, OSError, struct.error, subprocess.SubprocessError) as error:
            reason = f"Oodle exit code {error.returncode}" if isinstance(error, subprocess.CalledProcessError) else error
            messages.append(f"{name}: map image unavailable ({reason})")
    if not images_only and (not missing_only or not destination.is_file()):
        try:
            method, source, native_step = prepare_terrain(level, bounds, ooz, step)
            if method == "HM2":
                columns, rows = export_grid(source, destination, native_step, bounds)
            else:
                columns, rows = export_landmesh(source, bounds, destination)
            messages.append(f"{name}: {method}, {columns}x{rows}")
        except (ValueError, OSError, struct.error, subprocess.SubprocessError) as error:
            reason = f"Oodle exit code {error.returncode}" if isinstance(error, subprocess.CalledProcessError) else error
            if unpack:
                methods = [("landmesh", "LandMesh ray tracer"), ("hm2", "wt-unpack HM2")]
                if name.endswith("_tankmap"):
                    methods.reverse()
                for method, label in methods:
                    try:
                        columns, rows = export_raster(unpack, level, bounds, destination, method)
                        messages.append(f"{name}: {label}, {columns}x{rows}")
                        return messages
                    except (ImportError, KeyError, ValueError, OSError, subprocess.TimeoutExpired) as raster_error:
                        reason = f"{reason}; {raster_error}"
            messages.append(f"{name}: height unavailable ({reason})")
    return messages


def map_export_task(level, name, catalog, root, cache, ooz, unpack,
                    step=8, images_only=False, missing_only=True, refresh_images=False):
    default_asset = name if name.endswith("_tankmap") else f"{name}_map"
    thumbnails = root / "vendor" / "WT-Plotter" / "resources" / "map_images"
    reference = thumbnails / f"{default_asset}_thumb.png"
    if name in catalog.get("local_images_only", ()) or not reference.is_file():
        reference = None
    asset = catalog.get("asset_overrides", {}).get(name, default_asset)
    return (level, name, catalog["maps"][name], asset, reference, cache, ooz, unpack, step,
            images_only, missing_only, refresh_images)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("level", type=Path, help="a level file or the local War Thunder levels directory")
    parser.add_argument("--ooz", required=True, type=Path, help="path to the ooz decoder executable")
    parser.add_argument("--wt-unpack", type=Path, help="optional wt-unpack executable for LandMesh ray tracers")
    parser.add_argument("--step", type=int, default=8, help="number of native samples per exported interval")
    parser.add_argument("--images-only", action="store_true", help="cache calibrated map images without exporting heights")
    parser.add_argument("--all-levels", action="store_true", help="include every registered level in directory mode")
    parser.add_argument("--missing-only", action="store_true", help="keep existing height grids")
    parser.add_argument("--refresh-images", action="store_true", help="read cached map images again from the installation")
    parser.add_argument("--jobs", type=int, default=1, help="number of parallel level exports")
    parser.add_argument("--include", nargs="*", default=[],
                        help="additional registered levels, or a level filter with --images-only or --all-levels")
    args = parser.parse_args()
    if args.jobs < 1 or args.step < 1:
        parser.error("--jobs and --step must be positive")
    root = Path(__file__).resolve().parents[1]
    catalog = json.loads((root / "static" / "flight_map_bounds.json").read_text(encoding="utf-8"))
    bounds = catalog["maps"]
    cache = root / "cache" / "flight_maps"
    cache.mkdir(parents=True, exist_ok=True)
    ooz = args.ooz.resolve()
    unpack = args.wt_unpack.resolve() if args.wt_unpack else None
    paths = [args.level]
    if args.level.is_dir():
        registered = (path for path in args.level.glob("*.bin")
                      if path.stem in bounds or f"{path.stem}_tankmap" in bounds)
        if args.images_only or args.all_levels:
            paths = sorted(path for path in registered if not args.include or path.stem in args.include)
        else:
            paths = sorted(path for path in registered if not path.stem.startswith(("avg_", "avn_"))
                           or path.stem in args.include)
    maps = [(level, name) for level in paths for name in (level.stem, f"{level.stem}_tankmap") if name in bounds]
    if not maps:
        print(f"{args.level.name}: no calibrated map bounds")
    tasks = [map_export_task(level, name, catalog, root, cache, ooz, unpack, args.step,
                             args.images_only, args.missing_only, args.refresh_images) for level, name in maps]

    def print_reports(reports):
        for messages in reports:
            for message in messages:
                print(message, flush=True)

    if args.jobs > 1 and len(tasks) > 1:
        with ProcessPoolExecutor(max_workers=args.jobs) as workers:
            print_reports(workers.map(export_level, tasks))
    else:
        print_reports(map(export_level, tasks))


if __name__ == "__main__":
    main()
