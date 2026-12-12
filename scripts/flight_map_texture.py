"""Read the War Thunder installation's map textures for the terrain cache."""

from io import BytesIO
import struct
import subprocess


def map_texture(game, asset_name, decompress):
    archives = (
        (game / "content.hq/hq_tex/res/hq_tex_locations_maps.dxp.bin", f"{asset_name}$hq"),
        (game / "content/base/res/locations_maps.dxp.bin", asset_name),
    )
    for archive, name in archives:
        if not archive.is_file():
            continue
        with archive.open("rb") as stream:
            signature, version, count, table_size = struct.unpack("<4sIII", stream.read(16))
            if signature != b"DxP2" or version not in (2, 3):
                continue
            table = stream.read(table_size)
            names, headers, entries = (struct.unpack_from("<I", table, pos)[0] for pos in (0, 16, 32))
            for i in range(count):
                offset, = struct.unpack_from("<Q", table, names + 8 * i)
                asset = table[offset:table.index(b"\0", offset)].partition(b"*")[0]
                if asset != name.encode():
                    continue
                pos = headers + 32 * i
                codec, flags, width, height = struct.unpack_from("<4sIHH", table, pos + 4)
                if not width or not height:
                    break
                if codec not in (b"DXT1", b"DXT5"):
                    raise ValueError(f"unsupported map texture format {codec!r}")
                decoded, = struct.unpack_from("<I", table, pos + 24)
                if version == 2:
                    start, length = struct.unpack_from("<ii", table, entries + 24 * i + 12)
                else:
                    start, length = struct.unpack_from("<ii", table, entries + 12 * i + 4)
                if start < 0 or length <= 0:
                    raise ValueError("invalid map texture range")
                stream.seek(start)
                pixels = stream.read(length)
                compression = flags & 0xE0000000
                if compression == 0x60000000:
                    # DxP2 aligns texture records to eight bytes. The decoder
                    # expects the Oodle stream to end before that padding.
                    for padding in range(8):
                        try:
                            pixels = decompress(pixels[:length - padding], decoded)
                            break
                        except subprocess.CalledProcessError:
                            if padding == 7:
                                raise
                elif compression:
                    raise ValueError(f"unsupported map texture compression {compression:#x}")
                top_size = ((width + 3) // 4) * ((height + 3) // 4) * (8 if codec == b"DXT1" else 16)
                if len(pixels) < top_size:
                    raise ValueError("truncated map texture")
                header = struct.pack("<31I", 124, 0x81007, height, width, top_size, 0, 0, *([0] * 11),
                                     32, 4, int.from_bytes(codec, "little"), 0, 0, 0, 0, 0, 0x1000, 0, 0, 0, 0)
                return BytesIO(b"DDS " + header + pixels)
    raise ValueError("the calibrated map texture is missing from the local installation")


def export_map_texture(game, asset_name, destination, decompress, reference=None, *, tactical=False):
    from PIL import Image, ImageChops, ImageFilter, ImageStat

    with Image.open(map_texture(game, asset_name, decompress)) as source:
        image = source.convert("RGB")
    if reference is not None:
        with Image.open(reference) as source:
            thumb = source.convert("RGB")
        if image.width <= thumb.width or image.height <= thumb.height:
            raise ValueError("local map texture has no extra pixels")
        reduced = image.resize(thumb.size, Image.Resampling.BOX)

        def difference(candidate):
            return sum(ImageStat.Stat(ImageChops.difference(candidate, thumb)).mean) / 3

        transforms = (Image.Transpose.FLIP_LEFT_RIGHT, Image.Transpose.FLIP_TOP_BOTTOM, Image.Transpose.ROTATE_180)
        aligned = difference(reduced)
        if aligned > 3 or any(difference(reduced.transpose(transform)) <= aligned for transform in transforms):
            raise ValueError("local map texture does not match the calibrated thumbnail")
    image.thumbnail((4096, 4096), Image.Resampling.LANCZOS)
    if tactical:
        image = image.filter(ImageFilter.UnsharpMask(radius=1, percent=45, threshold=3))
        image.save(destination, "WEBP", lossless=True, method=3)
    else:
        image.save(destination, "WEBP", quality=88, method=4)
    return image.size
