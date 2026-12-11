"""Read world-space ground triangles from a Dagor level's lmap block."""

from array import array
from collections import deque
import math
import struct


def block_range(data, offset, limit):
    if not 0 <= offset <= limit - 4:
        raise ValueError("truncated LandMesh block header")
    size, = struct.unpack_from("<I", data, offset)
    start = offset + 4
    end = start + (size & 0x3FFFFFFF)
    if end > limit:
        raise ValueError("truncated LandMesh block")
    return start, end


class LandMesh:
    def __init__(self, data, oodle):
        # Disk layout and quantization described by ShioUmiusi/WT-MAP-ANALYZE,
        # docs/FORMAT.md, "lmap". Only the terrain LOD is needed here.
        tag, version, _, self.cell, self.nx, self.nz, self.ox, self.oz, _, mesh, detail, _, _ = struct.unpack_from(
            "<4sI2f5i4I", data
        )
        if (tag != b"lndm" or version != 4 or not math.isfinite(self.cell) or self.cell <= 0
                or self.nx <= 0 or self.nz <= 0 or self.nx * self.nz > 4096):
            raise ValueError("unsupported LandMesh header")
        offset = 36 + mesh
        limit = 36 + detail
        if not 52 <= offset < limit <= len(data):
            raise ValueError("invalid LandMesh offsets")
        _, _, tables, header_flags, texture_names_size = struct.unpack_from("<5I", data, offset)
        compressed_header = offset + 20 + texture_names_size
        start, end = block_range(data, compressed_header, limit)
        flags, = struct.unpack_from("<I", data, compressed_header)
        expanded, = struct.unpack_from("<I", data, start)
        if flags >> 30 != 2 or not 4 < end - start or not 0 < expanded <= 160_000_000:
            raise ValueError("unsupported LandMesh vertex compression")
        self.vertices = oodle(data[start + 4:end], expanded)
        table_start, count = struct.unpack_from("<II", self.vertices, 16)
        if not 0 < count == tables <= 4096 or table_start + 32 * count > len(self.vertices):
            raise ValueError("invalid LandMesh vertex table")
        self.buffers = []
        offset = header_flags & 0x3FFFFFFF
        for index in range(count):
            vertices, packed_stride, packed_indices, flags = struct.unpack_from("<4I", self.vertices, table_start + index * 32)
            stride, index_bytes = packed_stride & 255, packed_indices & 0x0FFFFFFF
            index_start = offset + vertices * stride
            if not 0 <= offset <= index_start <= index_start + index_bytes <= len(self.vertices):
                raise ValueError("LandMesh vertex buffer outside its block")
            self.buffers.append((vertices, offset, stride, index_start, index_bytes, bool(flags & 0x40)))
            offset = index_start + index_bytes
        cells_start, cells_end = block_range(data, end, limit)
        if cells_end != limit:
            raise ValueError("unexpected data after LandMesh cells")
        self.cells = []
        position = cells_start
        for _ in range(self.nx * self.nz):
            cell_start, position = block_range(data, position, cells_end)
            land_start, land_end = block_range(data, cell_start, position)
            elements = []
            if land_start < land_end:
                lod, lod_end = block_range(data, land_start, land_end)
                relative, num = struct.unpack_from("<II", data, lod)
                if num > 4096 or (num and lod + relative + num * 48 > lod_end):
                    raise ValueError("invalid LandMesh element table")
                for i in range(num):
                    element = lod + relative + i * 48
                    table, = struct.unpack_from("<I", data, element + 16)
                    start_vertex, count, start_index, faces = struct.unpack_from("<4i", data, element + 28)
                    if faces > 0:
                        if table >= len(self.buffers):
                            raise ValueError("LandMesh primitive references an unknown vertex buffer")
                        elements.append((table, start_vertex, count, start_index, faces))
            self.cells.append(elements)
        start, end = block_range(data, position, cells_end)
        n = self.nx * self.nz
        if end - start != n * 28 or end != cells_end:
            raise ValueError("invalid LandMesh bounds table")
        extents = [box for box in struct.iter_unpack("<6f", data[start:start + 24 * n])
                   if all(a < b for a, b in zip(box[:3], box[3:]))]
        if not extents:
            raise ValueError("LandMesh has no non-flat cell bounds")
        low, high = min(box[1] for box in extents), max(box[4] for box in extents)
        self.y0, self.ys = (low + high) / 2, (high - low) / (2 * 32767)
        self.bounds = (self.ox * self.cell, self.oz * self.cell,
                       (self.ox + self.nx) * self.cell, (self.oz + self.nz) * self.cell)

    def triangles(self, cx, cz):
        x0 = self.cell * (self.ox + cx + 0.5)
        z0 = self.cell * (self.oz + cz + 0.5)
        xs = self.cell / (2 * 32767)
        for table, first, count, index, faces in self.cells[cz * self.nx + cx]:
            vertices, start, stride, begin, length, wide = self.buffers[table]
            size = 4 if wide else 2
            if not (0 <= first < first + count <= vertices and stride >= 6 and 0 <= index * size <= (index + faces * 3) * size <= length):
                raise ValueError("LandMesh primitive range is invalid")
            points = []
            for i in range(first, first + count):
                x, y, z = struct.unpack_from("<3h", self.vertices, start + stride * i)
                points.append((x0 + x * xs, self.y0 + y * self.ys, z0 + z * xs))
            indices = memoryview(self.vertices)[begin + index * size:begin + (index + faces * 3) * size]
            for a, b, c in struct.iter_unpack("<3I" if wide else "<3H", indices):
                if not all(first <= i < first + count for i in (a, b, c)):
                    raise ValueError("LandMesh triangle references a different cell")
                yield points[a - first], points[b - first], points[c - first]

    def raster(self, extent, width, height, step_x, step_z):
        x0, z0, _, _ = extent
        data = array("f", [-math.inf]) * (width * height)
        inverse_x, inverse_z = 1 / step_x, 1 / step_z
        first_x = max(0, math.floor(extent[0] / self.cell) - self.ox - 1)
        first_z = max(0, math.floor(extent[1] / self.cell) - self.oz - 1)
        end_x = min(self.nx, math.floor(extent[2] / self.cell) - self.ox + 1)
        end_z = min(self.nz, math.floor(extent[3] / self.cell) - self.oz + 1)
        for cz in range(first_z, end_z):
            for cx in range(first_x, end_x):
                for a, b, c in self.triangles(cx, cz):
                    ax, bx, cx_ = ((p[0] - x0) * inverse_x for p in (a, b, c))
                    az, bz, cz_ = ((p[2] - z0) * inverse_z for p in (a, b, c))
                    first_x = max(0, math.ceil(min(ax, bx, cx_) - 0.0001))
                    last_x = min(width - 1, math.floor(max(ax, bx, cx_) + 0.0001))
                    first_z = max(0, math.ceil(min(az, bz, cz_) - 0.0001))
                    last_z = min(height - 1, math.floor(max(az, bz, cz_) + 0.0001))
                    if first_x > last_x or first_z > last_z:
                        continue
                    abx, abz, acx, acz = bx - ax, bz - az, cx_ - ax, cz_ - az
                    normal = abx * acz - abz * acx
                    if abs(normal) < 1e-12:
                        continue
                    ab_y, ac_y = b[1] - a[1], c[1] - a[1]
                    for iz in range(first_z, last_z + 1):
                        for ix in range(first_x, last_x + 1):
                            u = ((ix - ax) * acz - (iz - az) * acx) / normal
                            v = (abx * (iz - az) - abz * (ix - ax)) / normal
                            if u >= -0.0001 and v >= -0.0001 and u + v <= 1.0001:
                                i = iz * width + ix
                                data[i] = max(data[i], a[1] + u * ab_y + v * ac_y)
        fill_mesh_edges(data, width, height)
        return data


def fill_mesh_edges(data, width, height):
    holes = [i for i, height_value in enumerate(data) if not math.isfinite(height_value)]
    if len(holes) > len(data) * 0.03:
        raise ValueError(f"ground triangles cover only {1 - len(holes) / len(data):.1%} of the map")

    def neighbors(i):
        if i % width:
            yield i - 1
        if i % width < width - 1:
            yield i + 1
        if i >= width:
            yield i - width
        if i < width * (height - 1):
            yield i + width

    edge = deque(i for i in holes if any(math.isfinite(data[j]) for j in neighbors(i)))
    while edge:
        i = edge.popleft()
        if math.isfinite(data[i]):
            continue
        adjacent = list(neighbors(i))
        heights = [data[j] for j in adjacent if math.isfinite(data[j])]
        data[i] = sum(heights) / len(heights)
        edge.extend(j for j in adjacent if not math.isfinite(data[j]))
