'use strict';

const flightInstruments = (() => {
  const modeNames = {search: 'SRC 搜索', tws: 'TWS', stt: 'STT 锁定'};
  const grid = '#5f849451';
  const tick = '#a5bdca';
  const contactColor = '#a0dcf0';
  const lockColor = '#f3c58e';
  const missileColor = '#ffa5a2';

  function canvasFrame(canvas) {
    const {clientWidth: width, clientHeight: height} = canvas;
    const scale = Math.min(window.devicePixelRatio || 1, 2);
    const pixelWidth = Math.round(width * scale), pixelHeight = Math.round(height * scale);
    if (canvas.width !== pixelWidth || canvas.height !== pixelHeight) {
      canvas.width = pixelWidth;
      canvas.height = pixelHeight;
    }
    const ctx = canvas.getContext('2d');
    ctx.setTransform(scale, 0, 0, scale, 0, 0);
    ctx.clearRect(0, 0, width, height);
    ctx.font = '10px Segoe UI, sans-serif';
    return {ctx, width, height};
  }

  function line(ctx, x1, y1, x2, y2) {
    ctx.moveTo(x1, y1);
    ctx.lineTo(x2, y2);
  }

  function radar(canvas, sample, contacts) {
    const {ctx, width, height} = canvasFrame(canvas);
    const visible = contacts.filter(({bearing}) => Math.abs(bearing) <= Math.PI / 2);
    const longest = Math.max(0, ...visible.map(({distance}) => distance));
    const maxRange = [10, 20, 40, 80, 160, 320].find(km => longest <= km * 1000) ?? 640;
    const left = 23, right = width - 12, top = 10, bottom = height - 19;
    const horizontal = right - left, vertical = bottom - top;

    ctx.strokeStyle = grid;
    ctx.strokeRect(left, top, horizontal, vertical);
    ctx.beginPath();
    for (const fraction of [.25, .5, .75]) {
      line(ctx, left + horizontal * fraction, top, left + horizontal * fraction, bottom);
      line(ctx, left, top + vertical * fraction, right, top + vertical * fraction);
    }
    ctx.stroke();
    ctx.fillStyle = tick;
    ctx.textAlign = 'right';
    ctx.fillText(String(maxRange), left - 3, top + 4);
    ctx.fillText(String(maxRange / 2), left - 3, top + vertical / 2 + 4);
    ctx.textAlign = 'center';
    ctx.fillText('−90°', left, bottom + 13);
    ctx.fillText('0°', left + horizontal / 2, bottom + 13);
    ctx.fillText('+90°', right - 2, bottom + 13);

    for (const {bearing, distance, designation} of visible) {
      const x = left + horizontal * (.5 + bearing / Math.PI);
      const y = bottom - vertical * Math.min(1, distance / (maxRange * 1000));
      ctx.fillStyle = designation === 'lock' ? lockColor : contactColor;
      ctx.fillRect(x - 2, y - 2, 4, 4);
      if (designation) {
        ctx.strokeStyle = ctx.fillStyle;
        ctx.strokeRect(x - 5, y - 5, 10, 10);
      }
    }
    return {mode: modeNames[sample?.mode] ?? '无记录',
      status: sample ? `${visible.length} 个点迹 · 标尺 km` : '此时无雷达状态记录'};
  }

  function rwr(canvas, sources) {
    const {ctx, width, height} = canvasFrame(canvas);
    const x = width / 2, y = height / 2 + 2;
    const radius = Math.max(1, Math.min(width, height) / 2 - 15);
    ctx.strokeStyle = grid;
    ctx.setLineDash([2, 4]);
    ctx.beginPath();
    ctx.arc(x, y, radius * .55, 0, Math.PI * 2);
    line(ctx, x - radius, y, x + radius, y);
    line(ctx, x, y - radius, x, y + radius);
    ctx.stroke();
    ctx.setLineDash([]);
    ctx.beginPath();
    ctx.arc(x, y, radius, 0, Math.PI * 2);
    ctx.stroke();
    ctx.textAlign = 'center';
    ctx.fillStyle = tick;
    ctx.fillText('机头', x, y - radius - 4);
    ctx.beginPath();
    ctx.moveTo(x, y - 4);
    ctx.lineTo(x - 3, y + 3);
    ctx.lineTo(x + 3, y + 3);
    ctx.fill();

    ctx.lineWidth = 2;
    const counts = {scan: 0, lock: 0, missile: 0};
    for (const {bearing, kind} of sources) {
      counts[kind]++;
      const angle = bearing - Math.PI / 2;
      const dx = Math.cos(angle), dy = Math.sin(angle);
      ctx.beginPath();
      if (kind === 'scan') {
        ctx.fillStyle = contactColor;
        ctx.arc(x + dx * radius * .87, y + dy * radius * .87, 2, 0, Math.PI * 2);
        ctx.fill();
      } else if (kind === 'lock') {
        ctx.strokeStyle = lockColor;
        ctx.arc(x, y, radius, angle - .12, angle + .12);
        line(ctx, x + dx * radius * .75, y + dy * radius * .75, x + dx * radius, y + dy * radius);
        ctx.stroke();
      } else {
        ctx.fillStyle = missileColor;
        const tip = radius * .56, base = radius * .76;
        ctx.moveTo(x + dx * tip, y + dy * tip);
        ctx.lineTo(x + dx * base - dy * 4, y + dy * base + dx * 4);
        ctx.lineTo(x + dx * base + dy * 4, y + dy * base - dx * 4);
        ctx.closePath();
        ctx.fill();
      }
    }
    const status = [counts.scan && `扫描 ${counts.scan}`, counts.lock && `锁定 ${counts.lock}`,
      counts.missile && `导弹 ${counts.missile}`].filter(Boolean).join(' · ');
    const threat = counts.missile ? 'missile' : counts.lock ? 'lock' : counts.scan ? 'scan' : '';
    const mode = {missile: 'MSL', lock: 'STT', scan: 'TWS'}[threat] ?? '—';
    return {mode, threat, status: status || '无来向记录'};
  }

  return {radar, rwr};
})();
