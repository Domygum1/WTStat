"""Read user-supplied low-poly aircraft meshes for the locked replay camera."""
from math import hypot, isfinite


MIN_AIRCRAFT_RB = 13.7
MAX_OBJ_BYTES = 2 * 1024 * 1024
MAX_OBJ_VERTICES = 12000
MAX_OBJ_TRIANGLES = 4000
FAMILY_GROUP_SHADES = {"canopy": 0.56, "duct_shadow": 0.34, "nozzle": 0.72}


def load_aircraft_obj(path, *, group_shading=False):
    """Read OBJ geometry in meters with +X forward, +Y up and Z across the wings."""
    with path.open("rb") as source:
        data = source.read(MAX_OBJ_BYTES + 1)
    if len(data) > MAX_OBJ_BYTES:
        raise ValueError("aircraft OBJ is too large")

    vertices = []
    triangles = []
    shade = 1.0
    double_sided = False
    for line in data.decode("utf-8-sig").splitlines():
        fields = line.partition("#")[0].split()
        if not fields:
            continue
        if group_shading and fields[0] == "g":
            group = fields[1] if len(fields) > 1 else ""
            shade = FAMILY_GROUP_SHADES.get(group, 1.0)
            double_sided = group == "fin"
        if fields[0] == "v":
            if len(fields) < 4 or len(vertices) == MAX_OBJ_VERTICES:
                raise ValueError("invalid aircraft OBJ vertex list")
            point = tuple(float(value) for value in fields[1:4])
            if any(not isfinite(value) or abs(value) > 100 for value in point):
                raise ValueError("aircraft OBJ coordinates must be in meters")
            vertices.append(point)
        elif fields[0] == "f":
            if not 4 <= len(fields) <= 65 or len(triangles) + len(fields) - 3 > MAX_OBJ_TRIANGLES:
                raise ValueError("aircraft OBJ has invalid or too many faces")
            polygon = []
            for field in fields[1:]:
                index = int(field.split("/", 1)[0])
                if index == 0 or not -len(vertices) <= index <= len(vertices):
                    raise ValueError("invalid aircraft OBJ face index")
                polygon.append(index - 1 if index > 0 else len(vertices) + index)
            triangles.extend(((polygon[0], a, b), shade, double_sided) for a, b in zip(polygon[1:], polygon[2:]))

    faces = []
    for triangle, shade, double_sided in triangles:
        a, b, c = (vertices[index] for index in triangle)
        ux, uy, uz = (b[i] - a[i] for i in range(3))
        vx, vy, vz = (c[i] - a[i] for i in range(3))
        nx, ny, nz = uy * vz - uz * vy, uz * vx - ux * vz, ux * vy - uy * vx
        normal_length = hypot(nx, ny, nz)
        if normal_length > 1e-9:
            light = (0.31 * nx + 0.91 * ny - 0.27 * nz) / normal_length
            brightness = round(shade * (0.61 + 0.39 * max(0, min(1, light))), 3)
            faces.append((triangle, brightness, True) if double_sided else (triangle, brightness))
    if not faces:
        raise ValueError("aircraft OBJ has no drawable faces")
    return {"vertices": vertices, "faces": faces, "radius": max(hypot(*point) for point in vertices)}
