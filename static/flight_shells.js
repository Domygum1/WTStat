'use strict';

const flightShells = (() => {
  const cellSize = 64;
  const maxFlight = 5;
  const holdMs = 3500;
  const gravity = 9.81;
  const sub = (a, b) => a.map((value, i) => value - b[i]);
  const dot = (a, b) => a.reduce((sum, value, i) => sum + value * b[i], 0);
  const cross = ([x, y, z], [a, b, c]) => [y * c - z * b, z * a - x * c, x * b - y * a];

  function volume(corners) {
    const origin = corners[0];
    const [x, y, z] = [1, 4, 3].map(index => sub(corners[index], origin));
    const normals = [cross(y, z), cross(z, x), cross(x, y)];
    const determinant = dot(x, normals[0]);
    if (Math.abs(determinant) < .01) return null;
    return {origin, axes: normals.map(normal => normal.map(value => value / determinant))};
  }

  function enterBox(a, b, box) {
    const start = sub(a, box.origin), delta = sub(b, a);
    let enter = 0, exit = 1;
    for (const axis of box.axes) {
      const from = dot(start, axis), slope = dot(delta, axis);
      if (Math.abs(slope) < 1e-8) {
        if (from < 0 || from > 1) return null;
        continue;
      }
      const near = -from / slope, far = (1 - from) / slope;
      enter = Math.max(enter, Math.min(near, far));
      exit = Math.min(exit, Math.max(near, far));
      if (enter > exit) return null;
    }
    // The source may already be touching a bounding box.
    return enter > 1e-6 ? enter : null;
  }

  function cellRange(a, b) {
    const firstX = Math.floor(Math.min(a[0], b[0]) / cellSize);
    const lastX = Math.floor(Math.max(a[0], b[0]) / cellSize);
    const firstZ = Math.floor(Math.min(a[2], b[2]) / cellSize);
    const lastZ = Math.floor(Math.max(a[2], b[2]) / cellSize);
    const keys = [];
    for (let x = firstX; x <= lastX; x++) {
      for (let z = firstZ; z <= lastZ; z++) keys.push(`${x}:${z}`);
    }
    return keys;
  }

  function buildingCells(buildings) {
    const cells = new Map();
    for (const corners of buildings) {
      const box = volume(corners);
      if (!box) continue;
      const xs = corners.map(point => point[0]), zs = corners.map(point => point[2]);
      for (const key of cellRange([Math.min(...xs), 0, Math.min(...zs)], [Math.max(...xs), 0, Math.max(...zs)])) {
        if (!cells.has(key)) cells.set(key, []);
        cells.get(key).push(box);
      }
    }
    return cells;
  }

  function position(shot, seconds) {
    const [, x, y, z, vx, vy, vz] = shot;
    return [x + vx * seconds, y + vy * seconds - gravity * seconds ** 2 / 2, z + vz * seconds];
  }

  function estimator(heightfield, buildings = []) {
    const cells = buildingCells(buildings);
    const cache = new WeakMap();
    function trace(shot) {
      const speed = Math.hypot(...shot.slice(4, 7));
      const step = Math.min(.035, 5 / speed);
      const above = ([x, y, z]) => {
        const height = heightfield?.heightAt(x, z);
        return height == null ? null : y - height;
      };
      let a = position(shot, 0), firstHeight = above(a);
      for (let t = 0; t < maxFlight; t += step) {
        const end = Math.min(maxFlight, t + step), b = position(shot, end);
        const lastHeight = above(b);
        let fraction = Infinity;
        if (firstHeight != null && firstHeight > 0 && lastHeight != null && lastHeight <= 0) {
          let lo = 0, hi = 1;
          for (let i = 0; i < 7; i++) {
            const mid = (lo + hi) / 2;
            if (above(position(shot, t + (end - t) * mid)) > 0) lo = mid;
            else hi = mid;
          }
          fraction = hi;
        }
        if (cells.size) {
          for (const key of cellRange(a, b)) {
            for (const box of cells.get(key) || []) {
              const entry = enterBox(a, b, box);
              if (entry != null) fraction = Math.min(fraction, entry);
            }
          }
        }
        if (Number.isFinite(fraction)) return {seconds: t + (end - t) * fraction, impact: true};
        a = b;
        firstHeight = lastHeight;
      }
      return {seconds: .14, impact: false};
    }
    return shot => {
      if (!cache.has(shot)) cache.set(shot, heightfield || cells.size
        ? trace(shot) : {seconds: .14, impact: false});
      return cache.get(shot);
    };
  }

  return {estimator, position, maxFlight, holdMs};
})();
