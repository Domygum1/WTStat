'use strict';

// WTH1 stores an X/Z grid of little-endian uint16 heights. WTH2 adds the Z step.
const flightTerrain = {
  parse(buffer, bounds) {
    if (buffer.byteLength < 32) throw Error('Incomplete terrain header');
    const view = new DataView(buffer);
    const magic = view.getUint32(0, true);
    if (magic !== 0x31485457 && magic !== 0x32485457) throw Error('Unknown terrain format');
    const headerSize = magic === 0x32485457 ? 36 : 32;
    if (buffer.byteLength < headerSize) throw Error('Incomplete terrain header');
    const width = view.getUint32(4, true), height = view.getUint32(8, true);
    const x0 = view.getFloat32(12, true), z0 = view.getFloat32(16, true);
    const cell = view.getFloat32(20, true), base = view.getFloat32(24, true), range = view.getFloat32(28, true);
    const cellZ = headerSize === 36 ? view.getFloat32(32, true) : cell;
    if (width < 2 || height < 2 || width > 1025 || height > 1025 || buffer.byteLength !== headerSize + 2 * width * height ||
        ![x0, z0, cell, cellZ, base, range].every(Number.isFinite) || cell <= 0 || cellZ <= 0 || range <= 0) {
      throw Error('Invalid terrain dimensions');
    }
    const extent = [x0, z0, x0 + (width - 1) * cell, z0 + (height - 1) * cellZ];
    if (extent.some((edge, i) => Math.abs(edge - bounds[i]) > 0.01)) {
      throw Error('Terrain extent does not match the map');
    }
    const heights = new Float32Array(width * height);
    let lowest = Infinity, highest = -Infinity;
    for (let i = 0; i < heights.length; i++) {
      const y = base + view.getUint16(headerSize + 2 * i, true) * range / 65535;
      heights[i] = y;
      lowest = Math.min(lowest, y);
      highest = Math.max(highest, y);
    }
    return {
      width, height, x0, z0, cell, cellZ, heights, lowest, highest,
      heightAt(x, z) {
        if (x < bounds[0] || z < bounds[1] || x > bounds[2] || z > bounds[3]) return null;
        const column = Math.max(0, Math.min(width - 1, (x - x0) / cell));
        const row = Math.max(0, Math.min(height - 1, (z - z0) / cellZ));
        const ix = Math.min(Math.floor(column), width - 2), iz = Math.min(Math.floor(row), height - 2);
        const u = column - ix, v = row - iz;
        const i = iz * width + ix;
        const a = heights[i], b = heights[i + 1], c = heights[i + width], d = heights[i + width + 1];
        // Use the same triangle split as the rendered mesh.
        return u + v <= 1 ? a + u * (b - a) + v * (c - a) : d + (1 - v) * (b - d) + (1 - u) * (c - d);
      },
    };
  },

  matchesAirfields(grid, features) {
    const differences = [];
    for (const {kind, points, endpoint_heights: elevations} of features) {
      if (!kind.endsWith('airfield') || !elevations) continue;
      for (const [i, [x, z]] of points.entries()) {
        if (!Number.isFinite(elevations[i])) continue;
        const ground = grid.heightAt(x, z);
        differences.push(ground === null ? Infinity : Math.abs(ground - elevations[i]));
      }
    }
    // Allow local relief and runway structures on a downsampled mesh.
    differences.sort((a, b) => a - b);
    return differences.length < 4 || differences[Math.floor(differences.length / 2)] <= 150;
  },

  renderer(canvas, grid, map) {
    const gl = canvas.getContext('webgl2', {antialias: true, preserveDrawingBuffer: true});
    if (!gl) return null;
    const vertexShader = `#version 300 es
      layout(location = 0) in vec3 position;
      layout(location = 1) in vec3 normal;
      uniform vec3 focus;
      uniform vec3 rightAxis, upAxis, awayAxis;
      uniform vec2 viewScale;
      uniform float perspectiveNear;
      uniform vec4 mapBounds;
      out vec2 uv;
      out vec3 surfaceNormal;
      void main() {
        vec3 p = position - focus;
        vec2 xy = vec2(dot(p, rightAxis), dot(p, upAxis)) * viewScale;
        float depth = dot(p, awayAxis);
        gl_Position = perspectiveNear > 0.0 ? vec4(xy, depth - 2.0 * perspectiveNear, depth)
                                           : vec4(xy, depth * 0.0000005, 1.0);
        uv = vec2((position.x - mapBounds.x) / (mapBounds.z - mapBounds.x),
                  (mapBounds.w - position.z) / (mapBounds.w - mapBounds.y));
        surfaceNormal = normal;
      }`;
    const fragmentShader = `#version 300 es
      precision mediump float;
      uniform sampler2D mapImage;
      in vec2 uv;
      in vec3 surfaceNormal;
      out vec4 color;
      void main() {
        float light = dot(normalize(surfaceNormal), normalize(vec3(-0.45, 0.8, -0.38)));
        color = vec4(texture(mapImage, uv).rgb * (0.76 + 0.28 * max(light, 0.0)), 1.0);
      }`;
    function compile(type, source) {
      const shader = gl.createShader(type);
      gl.shaderSource(shader, source);
      gl.compileShader(shader);
      if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) throw Error(gl.getShaderInfoLog(shader));
      return shader;
    }
    const vertex = compile(gl.VERTEX_SHADER, vertexShader), fragment = compile(gl.FRAGMENT_SHADER, fragmentShader);
    const program = gl.createProgram();
    gl.attachShader(program, vertex);
    gl.attachShader(program, fragment);
    gl.linkProgram(program);
    gl.deleteShader(vertex);
    gl.deleteShader(fragment);
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) throw Error(gl.getProgramInfoLog(program));
    gl.useProgram(program);
    const uniforms = Object.fromEntries(['focus', 'rightAxis', 'upAxis', 'awayAxis', 'viewScale', 'perspectiveNear', 'mapBounds', 'mapImage']
      .map(name => [name, gl.getUniformLocation(program, name)]));
    const [minX, minZ, maxX, maxZ] = map.bounds;
    const {width, height, x0, z0, cell, cellZ, heights} = grid ?? {
      width: 2, height: 2, x0: minX, z0: minZ, heights: new Float32Array(4),
    };
    const stepX = cell ?? maxX - minX, stepZ = cellZ ?? maxZ - minZ;
    const vertices = new Float32Array(width * height * 6);
    const indices = new Uint32Array((width - 1) * (height - 1) * 6);
    let offset = 0;
    for (let z = 0; z < height; z++) {
      for (let x = 0; x < width; x++) {
        const i = z * width + x, j = i * 6;
        vertices[j] = x0 + x * stepX;
        vertices[j + 1] = heights[i];
        vertices[j + 2] = z0 + z * stepZ;
        vertices[j + 3] = heights[i - (x > 0 ? 1 : 0)] - heights[i + (x < width - 1 ? 1 : 0)];
        vertices[j + 4] = 2 * stepX;
        vertices[j + 5] = heights[i - (z > 0 ? width : 0)] - heights[i + (z < height - 1 ? width : 0)];
        if (z === height - 1 || x === width - 1) continue;
        indices[offset++] = i;
        indices[offset++] = i + width;
        indices[offset++] = i + 1;
        indices[offset++] = i + 1;
        indices[offset++] = i + width;
        indices[offset++] = i + width + 1;
      }
    }
    const vertexBuffer = gl.createBuffer(), indexBuffer = gl.createBuffer(), mapTexture = gl.createTexture();
    gl.bindBuffer(gl.ARRAY_BUFFER, vertexBuffer);
    gl.bufferData(gl.ARRAY_BUFFER, vertices, gl.STATIC_DRAW);
    gl.enableVertexAttribArray(0);
    gl.enableVertexAttribArray(1);
    gl.vertexAttribPointer(0, 3, gl.FLOAT, false, 24, 0);
    gl.vertexAttribPointer(1, 3, gl.FLOAT, false, 24, 12);
    gl.bindBuffer(gl.ELEMENT_ARRAY_BUFFER, indexBuffer);
    gl.bufferData(gl.ELEMENT_ARRAY_BUFFER, indices, gl.STATIC_DRAW);
    gl.activeTexture(gl.TEXTURE0);
    gl.bindTexture(gl.TEXTURE_2D, mapTexture);
    let texture = map.image;
    const textureSize = gl.getParameter(gl.MAX_TEXTURE_SIZE);
    const imageSize = Math.max(texture.naturalWidth, texture.naturalHeight);
    if (imageSize > textureSize) {
      const scale = textureSize / imageSize;
      texture = document.createElement('canvas');
      texture.width = Math.round(map.image.naturalWidth * scale);
      texture.height = Math.round(map.image.naturalHeight * scale);
      texture.getContext('2d').drawImage(map.image, 0, 0, texture.width, texture.height);
    }
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, texture);
    gl.generateMipmap(gl.TEXTURE_2D);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR_MIPMAP_LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    const anisotropy = gl.getExtension('EXT_texture_filter_anisotropic');
    if (anisotropy) {
      const supported = gl.getParameter(anisotropy.MAX_TEXTURE_MAX_ANISOTROPY_EXT);
      gl.texParameterf(gl.TEXTURE_2D, anisotropy.TEXTURE_MAX_ANISOTROPY_EXT, Math.min(8, supported));
    }
    gl.uniform1i(uniforms.mapImage, 0);
    gl.uniform4fv(uniforms.mapBounds, map.bounds);
    gl.enable(gl.DEPTH_TEST);
    // The replay camera basis projects the top of the terrain clockwise.
    gl.frontFace(gl.CW);
    gl.enable(gl.CULL_FACE);
    gl.clearColor(0, 0, 0, 0);
    function destroy() {
      gl.deleteTexture(mapTexture);
      gl.deleteBuffer(vertexBuffer);
      gl.deleteBuffer(indexBuffer);
      gl.deleteProgram(program);
    }
    if (gl.getError() !== gl.NO_ERROR) {
      destroy();
      return null;
    }
    let previousCamera;
    const count = indices.length;
    return {
      destroy,
      draw(projection, orbit, overlay) {
        if (gl.isContextLost()) return false;
        const {clientWidth, clientHeight, width: pixelWidth, height: pixelHeight} = overlay;
        const origin = projection.origin ?? [orbit.x, orbit.y, orbit.z];
        const key = [...origin, ...projection.right, ...projection.up, ...projection.away,
          projection.near, projection.factor, clientWidth, clientHeight, pixelWidth, pixelHeight].join(',');
        if (key === previousCamera) return true;
        previousCamera = key;
        if (canvas.width !== pixelWidth || canvas.height !== pixelHeight) {
          canvas.width = pixelWidth;
          canvas.height = pixelHeight;
        }
        gl.viewport(0, 0, pixelWidth, pixelHeight);
        gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);
        gl.uniform3fv(uniforms.focus, origin);
        gl.uniform3fv(uniforms.rightAxis, projection.right);
        gl.uniform3fv(uniforms.upAxis, projection.up);
        gl.uniform3fv(uniforms.awayAxis, projection.away);
        gl.uniform2f(uniforms.viewScale, 2 * projection.factor / clientWidth, 2 * projection.factor / clientHeight);
        gl.uniform1f(uniforms.perspectiveNear, projection.near ?? 0);
        gl.drawElements(gl.TRIANGLES, count, gl.UNSIGNED_INT, 0);
        return true;
      },
    };
  },
};
