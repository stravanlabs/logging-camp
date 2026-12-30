// Logging Camp dashboard. Plain JS, no build step, no dependencies.
'use strict';

// ---------- small helpers ----------

const SVGNS = 'http://www.w3.org/2000/svg';

// h builds a DOM element. Children that are strings become text nodes, so
// data from the API is never parsed as HTML.
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  setAttrs(el, attrs);
  for (const kid of kids.flat()) {
    if (kid == null || kid === false) continue;
    el.append(kid instanceof Node ? kid : String(kid));
  }
  return el;
}

// fill replaces an element's children, skipping null and false like h does.
function fill(el, ...kids) {
  el.replaceChildren(...kids.flat().filter((k) => k != null && k !== false));
}

function s(tag, attrs) {
  const el = document.createElementNS(SVGNS, tag);
  setAttrs(el, attrs);
  return el;
}

function setAttrs(el, attrs) {
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') el.setAttribute('class', v);
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else el.setAttribute(k, v === true ? '' : v);
  }
}

function store(key, value) {
  try {
    if (value === undefined) return localStorage.getItem('loggingcamp.' + key);
    localStorage.setItem('loggingcamp.' + key, value);
  } catch { /* private mode or blocked storage: fine, just don't remember */ }
  return null;
}

class HTTPError extends Error {}

async function api(path, opts) {
  const res = await fetch(path, { headers: { Accept: 'application/json' }, ...opts });
  if (res.status === 204) return null;
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new HTTPError(body.error || res.statusText), { status: res.status });
  return body;
}

function q(params) {
  const u = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (Array.isArray(v)) v.forEach((x) => u.append(k, x));
    else if (v != null && v !== '') u.set(k, v);
  }
  return u.toString();
}

// ---------- formatting ----------

function unitFor(metric) {
  if (/_pct$/.test(metric)) return 'pct';
  if (/_bytes_per_s$/.test(metric)) return 'bps';
  if (/_bytes$/.test(metric)) return 'bytes';
  if (/_seconds$/.test(metric)) return 'secs';
  if (/_per_s$/.test(metric)) return 'rate';
  return 'num';
}

const BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];

function trim(n, digits) {
  return n.toFixed(digits).replace(/\.0+$|(\.\d*?)0+$/, '$1');
}

function fmt(v, unit) {
  if (v == null || Number.isNaN(v)) return '–';
  switch (unit) {
    case 'pct': return trim(v, Math.abs(v) >= 10 ? 0 : 1) + '%';
    case 'bytes': return fmtBytes(v);
    case 'bps': return fmtBytes(v) + '/s';
    case 'secs': return fmtSeconds(v);
    case 'rate': return compact(v) + '/s';
    default: return compact(v);
  }
}

function fmtBytes(v) {
  const a = Math.abs(v);
  let k = 0;
  while (a >= Math.pow(1024, k + 1) && k < BYTE_UNITS.length - 1) k++;
  const n = v / Math.pow(1024, k);
  return trim(n, Math.abs(n) >= 100 || k === 0 ? 0 : 1) + ' ' + BYTE_UNITS[k];
}

function compact(v) {
  const a = Math.abs(v);
  if (a >= 1e9) return trim(v / 1e9, 1) + 'B';
  if (a >= 1e6) return trim(v / 1e6, 1) + 'M';
  if (a >= 1e4) return trim(v / 1e3, 1) + 'K';
  if (a >= 100) return trim(v, 0);
  return trim(v, 2);
}

// fmtSeconds shows a measured time, such as a request's, down to
// microseconds.
function fmtSeconds(v) {
  const a = Math.abs(v);
  if (a === 0 || a >= 60) return fmtDuration(v);
  if (a < 1e-3) return trim(v * 1e6, a < 1e-5 ? 1 : 0) + 'µs';
  if (a < 1) return trim(v * 1e3, a < 1e-2 ? 1 : 0) + 'ms';
  return trim(v, a < 10 ? 2 : 1) + 's';
}

function fmtDuration(sec) {
  sec = Math.max(0, Math.round(sec));
  const d = Math.floor(sec / 86400), hr = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60);
  if (d) return `${d}d ${hr}h`;
  if (hr) return `${hr}h ${m}m`;
  if (m) return `${m}m`;
  return `${sec}s`;
}

function ago(ts) {
  const d = Date.now() / 1000 - ts;
  return d < 5 ? 'just now' : fmtDuration(d) + ' ago';
}

const timeFmt = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' });
const dayFmt = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' });
const fullFmt = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' });

// ---------- icons ----------

function icon(name) {
  const paths = {
    up: '<circle cx="6" cy="6" r="5" fill="currentColor"/>',
    down: '<path d="M6 1 11.2 10.5H.8Z" fill="currentColor"/>',
    pending: '<circle cx="6" cy="6" r="4.25" fill="none" stroke="currentColor" stroke-width="1.5"/><circle cx="6" cy="6" r="1.6" fill="currentColor"/>',
    firing: '<path d="M6 1 11.2 10.5H.8Z" fill="currentColor"/>',
    sun: '<circle cx="8" cy="8" r="3" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M8 1v2M8 13v2M1 8h2M13 8h2M3 3l1.4 1.4M11.6 11.6 13 13M3 13l1.4-1.4M11.6 4.4 13 3" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/>',
    moon: '<path d="M13.5 9.6A5.7 5.7 0 0 1 6.4 2.5a5.7 5.7 0 1 0 7.1 7.1Z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/>',
    star: '<path d="m8 1.8 1.9 3.9 4.3.6-3.1 3 .7 4.3L8 11.6l-3.8 2 .7-4.3-3.1-3 4.3-.6Z" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/>',
    starred: '<path d="m8 1.8 1.9 3.9 4.3.6-3.1 3 .7 4.3L8 11.6l-3.8 2 .7-4.3-3.1-3 4.3-.6Z" fill="currentColor" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"/>',
    bell: '<path d="M4 6.8a4 4 0 0 1 8 0c0 2.9 1 4 1.6 4.6H2.4C3 10.8 4 9.7 4 6.8ZM6.4 13.4a1.7 1.7 0 0 0 3.2 0" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" stroke-linecap="round"/>',
    pin: '<path d="M10 1.8 14.2 6l-2 .9-2.6 2.6-.5 3.1-6.7-6.7 3.1-.5L8.1 2.8ZM5.8 10.2l-4 4" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" stroke-linecap="round"/>',
    muted: '<path d="M4 6.8a4 4 0 0 1 8 0c0 2.9 1 4 1.6 4.6H2.4C3 10.8 4 9.7 4 6.8ZM6.4 13.4a1.7 1.7 0 0 0 3.2 0M2 2l12 12" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round" stroke-linecap="round"/>',
  };
  const vb = ['sun', 'moon', 'star', 'starred', 'bell', 'muted', 'pin'].includes(name) ? '0 0 16 16' : '0 0 12 12';
  const el = document.createElementNS(SVGNS, 'svg');
  el.setAttribute('viewBox', vb);
  el.setAttribute('aria-hidden', 'true');
  el.innerHTML = paths[name]; // static markup above, never data
  return el;
}

// confirmClick asks for a second click before something that can't be
// undone, instead of a browser dialog.
function confirmClick(e, act) {
  const btn = e.currentTarget;
  if (!btn.hasAttribute('data-armed')) {
    const text = btn.textContent;
    btn.setAttribute('data-armed', '');
    btn.textContent = 'Click again to confirm';
    btn.disarm = setTimeout(() => { btn.removeAttribute('data-armed'); btn.textContent = text; }, 4000);
    return;
  }
  clearTimeout(btn.disarm);
  act();
}

function status(kind, label) {
  return h('span', { class: 'status ' + kind }, icon(kind), label);
}

// ---------- scales ----------

function niceStep(span, count) {
  const raw = span / Math.max(1, count);
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const f = raw / mag;
  return (f <= 1 ? 1 : f <= 2 ? 2 : f <= 2.5 ? 2.5 : f <= 5 ? 5 : 10) * mag;
}

// yTicks returns clean tick values from 0 (or the data minimum, if
// negative) to a rounded maximum. Byte axes step in powers of 1024.
function yTicks(min, max, unit, count) {
  min = Math.min(0, min);
  if (max <= min) max = min + (unit === 'pct' ? 1 : 1);
  let scale = 1;
  if (unit === 'bytes' || unit === 'bps') {
    while (max / scale >= 1024) scale *= 1024;
  }
  const step = niceStep((max - min) / scale, count) * scale;
  let top = Math.ceil(max / step) * step;
  if (unit === 'pct' && top > 100 && max <= 100) top = 100;
  const ticks = [];
  for (let v = Math.floor(min / step) * step; v <= top + step / 1e6; v += step) ticks.push(v);
  return { ticks, lo: ticks[0], hi: top };
}

const TIME_STEPS = [60, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400, 172800, 604800];

function xTicks(from, to, width, fmt = timeFmt) {
  const want = Math.max(2, Math.floor(width / 90));
  const iv = TIME_STEPS.find((st) => (to - from) / st <= want) || 604800;
  // Align to local wall-clock boundaries, not UTC ones.
  const off = new Date(from * 1000).getTimezoneOffset() * 60;
  const ticks = [];
  for (let t = Math.ceil((from - off) / iv) * iv + off; t <= to; t += iv) ticks.push(t);
  const label = (t) => {
    const d = new Date(t * 1000);
    if (iv >= 86400 || (d.getHours() === 0 && d.getMinutes() === 0 && to - from > 86400)) return dayFmt.format(d);
    return fmt.format(d);
  };
  return ticks.map((t) => ({ t, label: label(t) }));
}

// ---------- line chart ----------

// Events are deploys, restarts and notes, drawn on every chart as dashed
// lines with a flag on top, so a spike can be read against what changed.
// exactHost is a host filter that names one host, or null for a glob.
const exactHost = (v) => (v && !/[*?,]/.test(v) ? v : null);

async function loadEvents(from, to, host) {
  try {
    return (await api('/api/v1/events?' + q({ from: Math.floor(from), to: Math.ceil(to), host: host || null }))).events;
  } catch {
    return []; // markers are a bonus; the chart still works without them
  }
}

function drawEvents(svg, events, from, to, x, top, ph) {
  for (const ev of events) {
    if (ev.ts < from || ev.ts > to) continue;
    const ex = Math.round(x(ev.ts)) + 0.5;
    svg.append(s('line', { class: 'evt', x1: ex, x2: ex, y1: top, y2: top + ph }),
      s('path', { class: 'evt-flag', d: `M${ex - 4.5} ${top - 2}h9l-4.5 6z` }));
  }
}

// eventRows lists the events from lo up to hi in a tooltip.
function eventRows(tip, events, lo, hi) {
  for (const ev of events) {
    if (ev.ts >= lo && ev.ts < hi) {
      tip.append(h('div', { class: 'row evt' }, h('i', { class: 'key evt-key' }),
        h('span', null, `${clockFmt.format(new Date(ev.ts * 1000))} · ${ev.title}`)));
    }
  }
}

const SLOTS = 8;

// LineChart draws time series as SVG with a crosshair tooltip. Colors
// follow the series key, so a series keeps its color across refreshes and
// when others are toggled off.
class LineChart {
  constructor(parent, { unit = 'num', height = 180, legend = true, onPick = null } = {}) {
    this.unit = unit;
    this.height = height;
    this.showLegend = legend;
    this.onPick = onPick; // called with a time when the chart is clicked
    this.marks = null;    // { step, buckets: [[ts, n]] }: error lines along the bottom
    this.marker = null;   // a time to draw a line at
    this.events = [];     // deploys, restarts and notes: [{ ts, title }]
    this.series = [];
    this.hidden = new Set();
    this.slots = new Map();
    this.overflow = 0;
    this.range = null;
    this.hoverIdx = null;

    this.el = h('div', { class: 'chart', tabindex: '0', role: 'img' });
    this.svg = s('svg', { height: this.height });
    this.tip = h('div', { class: 'tip', role: 'presentation' });
    this.el.append(this.svg, this.tip);
    this.legendEl = h('table', { class: 'legend' });
    this.noteEl = h('p', { class: 'note' });
    parent.append(this.el);
    if (legend) parent.append(this.legendEl);
    parent.append(this.noteEl);

    this.ro = new ResizeObserver(() => this.render());
    this.ro.observe(this.el);
    this.el.addEventListener('pointermove', (e) => this.hover(e.clientX));
    this.el.addEventListener('pointerleave', () => this.unhover());
    this.el.addEventListener('blur', () => this.unhover());
    this.el.addEventListener('keydown', (e) => this.key(e));
    if (onPick) {
      this.el.classList.add('pickable');
      this.el.addEventListener('click', () => { if (this.hoverIdx != null) this.onPick(this.times[this.hoverIdx]); });
    }
  }

  destroy() { this.ro.disconnect(); }

  // setMarks shows error log lines as a strip along the bottom of the plot,
  // so a spike in a metric can be read against errors at the same time.
  setMarks(marks) {
    this.marks = marks;
    this.render();
  }

  setEvents(events) {
    this.events = events || [];
    this.render();
  }

  markAt(t) {
    if (!this.marks) return 0;
    const b = this.marks.buckets.find(([ts]) => t >= ts && t < ts + this.marks.step);
    return b ? b[1] : 0;
  }

  // series: [{ key, label, points: [[ts, value], ...] }]
  setData(series, range) {
    this.range = range;
    // Keep at most eight lines; colors are never cycled. The busiest series
    // win, and the rest are reported under the chart.
    const ranked = [...series].sort((a, b) => peak(b) - peak(a));
    const shown = ranked.slice(0, SLOTS);
    this.overflow = ranked.length - shown.length;
    const shownKeys = new Set(shown.map((x) => x.key));
    for (const [k] of this.slots) if (!shownKeys.has(k)) this.slots.delete(k);
    const used = new Set(this.slots.values());
    for (const x of series) {
      if (!shownKeys.has(x.key) || this.slots.has(x.key)) continue;
      let slot = 1;
      while (used.has(slot)) slot++;
      this.slots.set(x.key, slot);
      used.add(slot);
    }
    // Draw in the caller's order so legends read predictably.
    this.series = series.filter((x) => shownKeys.has(x.key)).map((x) => {
      const pts = x.points;
      const vals = pts.map((p) => p[1]);
      return {
        ...x,
        color: `var(--s${this.slots.get(x.key)})`,
        byTs: new Map(pts),
        last: vals.length ? vals[vals.length - 1] : null,
        avg: vals.length ? vals.reduce((a, b) => a + b, 0) / vals.length : null,
        max: vals.length ? Math.max(...vals) : null,
      };
    });
    const ts = new Set();
    for (const x of this.series) for (const p of x.points) ts.add(p[0]);
    this.times = [...ts].sort((a, b) => a - b);
    this.render();
    this.renderLegend();
    this.noteEl.textContent = this.overflow > 0 ? `${this.overflow} more series not shown. Narrow the query in Explore.` : '';
    this.noteEl.hidden = this.overflow <= 0;
  }

  visible() { return this.series.filter((x) => !this.hidden.has(x.key)); }

  render() {
    const w = this.el.clientWidth;
    if (!w || !this.range) return;
    const { from, to, step } = this.range;
    const H = this.height;
    const vis = this.visible();
    let lo = Infinity, hi = -Infinity;
    for (const x of vis) for (const [, v] of x.points) { if (v < lo) lo = v; if (v > hi) hi = v; }
    if (lo === Infinity) { lo = 0; hi = this.unit === 'pct' ? 100 : 1; }
    const yt = yTicks(lo, hi, this.unit, H < 140 ? 2 : 4);
    const labels = yt.ticks.map((v) => fmt(v, this.unit));
    const left = Math.max(28, Math.max(...labels.map((l) => l.length)) * 6.4 + 10);
    const right = 8, top = 8, bottom = 22;
    const pw = Math.max(10, w - left - right), ph = H - top - bottom;
    const x = (t) => left + ((t - from) / (to - from)) * pw;
    const y = (v) => top + ph - ((v - yt.lo) / (yt.hi - yt.lo || 1)) * ph;
    this.geom = { x, y, left, pw, from, to };

    const svg = this.svg;
    svg.replaceChildren();
    svg.setAttribute('width', w);
    svg.setAttribute('height', H);

    const grid = s('g', { class: 'grid' });
    yt.ticks.forEach((v, i) => {
      const yy = Math.round(y(v)) + 0.5;
      if (v !== 0) grid.append(s('line', { x1: left, x2: left + pw, y1: yy, y2: yy }));
      const t = s('text', { x: left - 8, y: yy + 3.5, 'text-anchor': 'end' });
      t.textContent = labels[i];
      svg.append(t);
    });
    svg.append(grid);
    const base = Math.round(y(Math.max(yt.lo, 0))) + 0.5;
    svg.append(s('line', { class: 'baseline', x1: left, x2: left + pw, y1: base, y2: base }));

    for (const tk of xTicks(from, to, pw)) {
      // Drop a label that would hang past either end of the plot.
      const half = tk.label.length * 3.2;
      if (x(tk.t) - half < left - 4 || x(tk.t) + half > left + pw + right) continue;
      const t = s('text', { x: x(tk.t), y: H - 6, 'text-anchor': 'middle' });
      t.textContent = tk.label;
      svg.append(t);
    }

    if (!vis.length || !this.times.length) {
      const t = s('text', { class: 'empty', x: left + pw / 2, y: top + ph / 2, 'text-anchor': 'middle' });
      t.textContent = this.series.length ? 'All series hidden' : 'No data in this range';
      svg.append(t);
    }

    // A gap longer than a few buckets is missing data; break the line.
    const gap = step * 2.5;
    for (const sr of vis) {
      let d = '', prev = null;
      for (const [t, v] of sr.points) {
        d += (prev == null || t - prev > gap ? 'M' : 'L') + x(t).toFixed(1) + ' ' + y(v).toFixed(1);
        prev = t;
      }
      if (vis.length === 1 && sr.points.length > 1) {
        // A single series gets a faint wash down to the baseline.
        let area = '', start = null, last = null;
        const flush = () => { if (start != null) area += `L${x(last).toFixed(1)} ${base}L${x(start).toFixed(1)} ${base}Z`; };
        for (const [t, v] of sr.points) {
          if (last == null || t - last > gap) { flush(); area += `M${x(t).toFixed(1)} ${base}`; start = t; }
          area += `L${x(t).toFixed(1)} ${y(v).toFixed(1)}`;
          last = t;
        }
        flush();
        svg.append(s('path', { class: 'area', d: area, fill: sr.color }));
      }
      svg.append(s('path', { class: 'line', d, stroke: sr.color }));
    }

    if (this.marks) {
      const peakN = Math.max(1, ...this.marks.buckets.map((b) => b[1]));
      const rug = s('g', { class: 'rug' });
      for (const [ts, n] of this.marks.buckets) {
        if (!n || ts + this.marks.step < from || ts > to) continue;
        const x0 = Math.max(left, x(ts)), x1 = Math.min(left + pw, x(ts + this.marks.step));
        rug.append(s('rect', { x: x0, y: top + ph + 2, width: Math.max(1.5, x1 - x0 - 0.5), height: 4, rx: 1, opacity: (0.35 + 0.65 * n / peakN).toFixed(2) }));
      }
      svg.append(rug);
    }
    if (this.marker != null && this.marker >= from && this.marker <= to) {
      const mx = Math.round(x(this.marker)) + 0.5;
      svg.append(s('line', { class: 'marker', x1: mx, x2: mx, y1: top, y2: top + ph }));
    }
    drawEvents(svg, this.events, from, to, x, top, ph);

    this.cross = s('line', { class: 'cross', y1: top, y2: top + ph, visibility: 'hidden' });
    this.dots = s('g');
    svg.append(this.cross, this.dots);
    this.el.setAttribute('aria-label', this.describe());
    if (this.hoverIdx != null) this.showIdx(this.hoverIdx);
  }

  describe() {
    if (!this.series.length) return 'Chart with no data';
    return 'Chart: ' + this.series.map((x) => `${x.label} now ${fmt(x.last, this.unit)}`).join('; ');
  }

  hover(clientX) {
    if (!this.geom || !this.times.length) return;
    const r = this.el.getBoundingClientRect();
    const { left, pw, from, to } = this.geom;
    const t = from + ((clientX - r.left - left) / pw) * (to - from);
    let best = 0;
    for (let i = 1; i < this.times.length; i++) {
      if (Math.abs(this.times[i] - t) < Math.abs(this.times[best] - t)) best = i;
    }
    this.showIdx(best);
  }

  key(e) {
    if (!this.times.length) return;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      const i = this.hoverIdx ?? this.times.length - 1;
      this.showIdx(Math.max(0, Math.min(this.times.length - 1, i + (e.key === 'ArrowLeft' ? -1 : 1))));
    } else if (e.key === 'Enter' && this.onPick && this.hoverIdx != null) this.onPick(this.times[this.hoverIdx]);
    else if (e.key === 'Escape') this.unhover();
  }

  showIdx(i) {
    this.hoverIdx = i;
    const t = this.times[i];
    if (t == null || !this.geom) return;
    const { x, y } = this.geom;
    const xx = Math.round(x(t)) + 0.5;
    this.cross.setAttribute('x1', xx);
    this.cross.setAttribute('x2', xx);
    this.cross.setAttribute('visibility', 'visible');
    this.dots.replaceChildren();
    const rows = [];
    for (const sr of this.visible()) {
      const v = sr.byTs.get(t);
      if (v == null) continue;
      this.dots.append(s('circle', { class: 'dot', cx: xx, cy: y(v), r: 4, fill: sr.color }));
      rows.push([v, sr]);
    }
    rows.sort((a, b) => b[0] - a[0]);
    this.tip.replaceChildren(
      h('div', { class: 't' }, fullFmt.format(new Date(t * 1000))),
      ...rows.map(([v, sr]) => h('div', { class: 'row' },
        h('i', { class: 'key', style: `background:${sr.color}` }),
        h('b', null, fmt(v, this.unit)),
        h('span', null, sr.label))),
    );
    if (!rows.length) this.tip.append(h('div', { class: 'row' }, h('span', null, 'No value')));
    // The events whose markers are nearer this point than its neighbours,
    // so hovering on a marker always lists it.
    const ts = this.times;
    eventRows(this.tip, this.events, i > 0 ? (ts[i - 1] + t) / 2 : -Infinity, i < ts.length - 1 ? (t + ts[i + 1]) / 2 : Infinity);
    const errs = this.markAt(t);
    if (errs) this.tip.append(h('div', { class: 'row' }, h('i', { class: 'key', style: 'background:var(--critical)' }), h('b', null, countFmt.format(errs)), h('span', null, `error log line${errs === 1 ? '' : 's'}`)));
    if (this.onPick) this.tip.append(h('div', { class: 'row hint' }, h('span', null, 'Click for logs from this time')));
    this.tip.style.display = 'block';
    const tw = this.tip.offsetWidth;
    const W = this.el.clientWidth;
    let lx = xx + 14;
    if (lx + tw > W) lx = xx - 14 - tw;
    this.tip.style.left = Math.max(0, lx) + 'px';
    this.tip.style.top = '4px';
  }

  unhover() {
    this.hoverIdx = null;
    this.tip.style.display = 'none';
    if (this.cross) this.cross.setAttribute('visibility', 'hidden');
    if (this.dots) this.dots.replaceChildren();
  }

  renderLegend() {
    if (!this.showLegend) return;
    const multi = this.series.length > 1;
    this.legendEl.hidden = !this.series.length;
    const head = h('tr', null, h('th', null, multi ? 'Series' : ''), h('th', null, 'Now'), h('th', null, 'Avg'), h('th', null, 'Max'));
    const rows = this.series.map((sr) => {
      const off = this.hidden.has(sr.key);
      const tr = h('tr', {
        class: 'series' + (off ? ' off' : ''),
        tabindex: multi ? '0' : null,
        'aria-pressed': multi ? String(!off) : null,
        title: multi ? 'Show or hide this series' : null,
      },
      h('td', null, h('span', { class: 'name' }, h('i', { class: 'key', style: `background:${sr.color}` }), h('span', null, sr.label))),
      h('td', null, fmt(sr.last, this.unit)),
      h('td', null, fmt(sr.avg, this.unit)),
      h('td', null, fmt(sr.max, this.unit)));
      if (multi) {
        const toggle = () => {
          if (this.hidden.has(sr.key)) this.hidden.delete(sr.key); else this.hidden.add(sr.key);
          this.render();
          this.renderLegend();
        };
        tr.addEventListener('click', toggle);
        tr.addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(); } });
      }
      return tr;
    });
    this.legendEl.replaceChildren(h('thead', null, head), h('tbody', null, rows));
  }
}

function peak(x) {
  let m = -Infinity;
  for (const p of x.points) if (p[1] > m) m = p[1];
  return m;
}

function sparkline(points, span = 3600, width = 96, height = 24) {
  const svg = s('svg', { class: 'spark', width, height, viewBox: `0 0 ${width} ${height}`, 'aria-hidden': 'true' });
  if (!points || points.length < 2) return svg;
  const t1 = Date.now() / 1000, t0 = t1 - span;
  const hi = Math.max(10, ...points.map((p) => p[1]));
  const x = (t) => 2 + (Math.max(0, t - t0) / span) * (width - 6);
  const y = (v) => height - 3 - (v / hi) * (height - 6);
  svg.append(s('path', { d: points.map((p, i) => (i ? 'L' : 'M') + x(p[0]).toFixed(1) + ' ' + y(p[1]).toFixed(1)).join('') }));
  const last = points[points.length - 1];
  svg.append(s('circle', { cx: x(last[0]), cy: y(last[1]), r: 2.5 }));
  return svg;
}

function meter(v, unit = 'pct', warn = 80, crit = 90) {
  if (v == null) return h('span', { class: 'muted' }, '–');
  const sev = v >= crit ? 'critical' : v >= warn ? 'warning' : '';
  return h('div', { class: 'meter' },
    h('div', { class: 'track' }, h('div', { class: 'fill ' + sev, style: `width:${Math.min(100, Math.max(0, v))}%` })),
    h('span', { class: 'v' }, fmt(v, unit)));
}

// ---------- app shell ----------

const RANGES = [['1h', 3600], ['6h', 21600], ['24h', 86400], ['7d', 604800]];
const app = {
  range: RANGES.some((r) => r[0] === store('range')) ? store('range') : '1h',
  paused: false,
  view: null,
  lastUpdate: null,
};

function rangeSeconds() { return RANGES.find((r) => r[0] === app.range)[1]; }

function rangePicker(onChange) {
  const wrap = h('div', { class: 'segmented', role: 'group', 'aria-label': 'Time range' });
  for (const [label] of RANGES) {
    wrap.append(h('button', {
      type: 'button', 'aria-pressed': String(label === app.range),
      onclick: () => {
        app.range = label;
        store('range', label);
        wrap.querySelectorAll('button').forEach((b) => b.setAttribute('aria-pressed', String(b.textContent === label)));
        onChange();
      },
    }, label));
  }
  return wrap;
}

function setNav(name) {
  document.querySelectorAll('.nav a').forEach((a) => {
    if (a.dataset.nav === name) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  });
}

function banner(main, err) {
  let b = main.querySelector(':scope > .banner');
  if (!err) { b?.remove(); return; }
  if (!b) { b = h('div', { class: 'banner', role: 'alert' }); main.prepend(b); }
  b.textContent = err instanceof HTTPError ? err.message : 'Can’t reach the Logging Camp server. Showing the last data received.';
}

function markUpdated() {
  app.lastUpdate = new Date();
  document.querySelector('.live .when').textContent = 'Updated ' + timeFmt.format(app.lastUpdate);
}

async function route() {
  app.view?.destroy?.();
  const main = document.getElementById('view');
  const toolbar = document.getElementById('toolbar');
  main.replaceChildren();
  toolbar.replaceChildren();
  toolbar.className = 'toolbar';
  const hash = location.hash.replace(/^#/, '') || '/';
  const [path, query] = hash.split('?');
  const params = new URLSearchParams(query || '');
  let view;
  if (path.startsWith('/host/')) view = hostView(decodeURIComponent(path.slice(6)), params, main, toolbar);
  else if (path === '/explore') view = exploreView(params, main, toolbar);
  else if (path === '/alerts') view = alertsView(main, toolbar);
  else if (path === '/uptime') view = uptimeView(main, toolbar);
  else if (path === '/logs') view = logsView(params, main, toolbar);
  else if (path === '/traces') view = tracesView(params, main, toolbar);
  else if (path.startsWith('/trace/')) view = traceView(decodeURIComponent(path.slice(7)), main, toolbar);
  else view = hostsView(main, toolbar);
  app.view = view;
  setNav(view.nav);
  await refresh();
}

async function refresh() {
  const main = document.getElementById('view');
  const view = app.view;
  if (!view) return;
  main.classList.add('loading');
  try {
    await view.refresh();
    if (view !== app.view) return;
    banner(main, null);
    markUpdated();
  } catch (err) {
    if (view === app.view) banner(main, err);
  } finally {
    main.classList.remove('loading');
  }
}

// ---------- views ----------

function hostsView(main, toolbar) {
  document.title = 'Hosts · Logging Camp';
  let filter = '';
  let last = null;
  const search = h('input', {
    class: 'search', type: 'search', placeholder: 'Filter by name, tag or OS', 'aria-label': 'Filter hosts',
    oninput: (e) => { filter = e.target.value.trim().toLowerCase(); if (last) draw(...last); },
  });
  toolbar.append(h('label', { class: 'field' }, search));

  const tiles = h('div', { class: 'tiles' });
  const pinsEl = h('section', { class: 'pinned', hidden: true, 'aria-label': 'Pinned charts' });
  const pinsHead = h('div', { class: 'pinned-head' }, h('h2', { class: 'section-title' }, 'Pinned'), rangePicker(() => refresh()));
  const pinGrid = h('div', { class: 'panels' });
  pinsEl.append(pinsHead, pinGrid);
  const body = h('div');
  const notice = h('div', { class: 'notice', role: 'status', hidden: true });
  const plan = h('p', { class: 'plan' });
  main.append(notice, tiles, pinsEl, body, plan);
  const pinned = new Map(); // pin id -> { pin, card, chart, sub }

  function pinCard(pin) {
    const p = pin.params;
    const sub = h('div', { class: 'sub' });
    const unpin = h('button', { class: 'btn', type: 'button', title: 'Take this chart off the Hosts page' }, 'Unpin');
    const card = h('section', { class: 'card panel' },
      h('div', { class: 'head' }, h('div', null, h('h3', null, h('a', { href: (pin.kind === 'metric' ? '#/explore?' : '#/logs?') + q(p) }, pin.title)), sub), unpin));
    unpin.addEventListener('click', async () => {
      unpin.disabled = true;
      try { await api('/api/v1/pins/' + pin.id, { method: 'DELETE' }); } catch { unpin.disabled = false; }
      refresh();
    });
    let chart;
    if (pin.kind === 'logs') {
      chart = new VolumeChart(card, (from, to) => { location.hash = '#/logs?' + q({ ...p, from, to }); });
    } else {
      const c = parseChart(p.chart);
      const unit = pin.kind === 'metric' ? unitFor(p.metric || '') : c?.field && c.fn !== 'count' ? fieldUnit(c.field).unit : 'num';
      chart = new LineChart(card, { unit, height: 180 });
    }
    return { pin, card, chart, sub };
  }

  // loadPin draws one pinned chart. A pin that fails says so on its card.
  async function loadPin({ pin, chart, sub }, events) {
    const p = pin.params;
    const range = rangeSeconds() + 's';
    const filters = { q: p.q, host: p.host, source: p.source, level: p.level, range };
    try {
      if (pin.kind === 'metric') {
        const res = await api('/api/v1/query?' + q({ ...p, range }));
        sub.textContent = `${p.agg || 'avg'} per ${fmtDuration(res.step)}`;
        chart.setData(querySeries(res, p.metric), res);
      } else if (pin.kind === 'logstat') {
        const c = parseChart(p.chart) || { fn: 'count', field: '' };
        const u = c.field && c.fn !== 'count' ? fieldUnit(c.field) : { unit: 'num', scale: 1 };
        const res = await api('/api/v1/logs/stats?' + q({ ...filters, fn: c.fn, field: c.field || null, by: p.by }));
        sub.textContent = `per ${fmtDuration(res.step)}`;
        chart.setData(statSeries(res, c.fn, c.field, u), res);
      } else {
        const hist = await api('/api/v1/logs/histogram?' + q(filters));
        chart.setData(hist);
        sub.textContent = `${countFmt.format(chart.totals().reduce((a, b) => a + b, 0))} lines, counted per ${fmtDuration(hist.step)}`;
      }
      chart.setEvents(await events(p.host));
    } catch (e) {
      sub.textContent = 'Couldn’t load this chart: ' + e.message;
    }
  }

  async function drawPins(pins) {
    pinsEl.hidden = !pins.length;
    for (const [id, x] of pinned) {
      if (!pins.some((pin) => pin.id === id)) { x.chart.destroy(); pinned.delete(id); }
    }
    for (const pin of pins) if (!pinned.has(pin.id)) pinned.set(pin.id, pinCard(pin));
    fill(pinGrid, pins.map((pin) => pinned.get(pin.id).card));
    // Deploys and restarts, fetched once per host filter.
    const to = Date.now() / 1000;
    const byHost = new Map();
    const events = (host) => {
      const key = exactHost(host) || '';
      if (!byHost.has(key)) byHost.set(key, loadEvents(to - rangeSeconds(), to, key || null));
      return byHost.get(key);
    };
    await Promise.all(pins.map((pin) => loadPin(pinned.get(pin.id), events)));
  }

  function tile(label, value, kind) {
    return h('div', { class: 'card tile' }, h('div', { class: 'label' }, label),
      h('div', { class: 'value' }, kind ? h('span', { class: 'status ' + kind }, icon(kind)) : null, value));
  }

  // The license line under the table, and a notice above it when a host is
  // turned away or the key has a problem.
  function drawLicense(lic) {
    const link = (text) => h('a', { href: lic.url, target: '_blank', rel: 'noreferrer' }, text);
    const day = (d) => new Date(d + 'T00:00').toLocaleDateString(undefined, { dateStyle: 'medium' });
    const kind = { personal: 'personal use', 'open-source': 'open source' }[lic.kind];
    fill(plan, ...(lic.active
      ? [`Licensed${lic.name ? ' to ' + lic.name : ''}${kind ? ` for ${kind}` : ''}. Includes versions released up to ${day(lic.updates_until)}.`]
      : lic.checking ? ['Checking the license key…']
      : [`${lic.hosts} of ${lic.free_hosts} free hosts in use. `, link('Pricing')]));
    const n = lic.refused.length;
    const names = lic.refused.slice(0, 5).join(', ') + (n > 5 ? ` and ${n - 5} more` : '');
    notice.hidden = !n && !lic.problem;
    fill(notice,
      lic.problem ? h('p', null, h('b', null, 'The license key isn’t in use: '), lic.problem + '.') : null,
      n ? h('p', null, h('b', null, n === 1 ? '1 host isn’t being monitored: ' : `${n} hosts aren’t being monitored: `), names,
        `. Without a license, Logging Camp monitors up to ${lic.free_hosts} hosts. Add a key, or remove a host you no longer need. `, link('See pricing')) : null);
  }

  function draw(hosts, spark, firing) {
    const up = hosts.filter((x) => x.status === 'up').length;
    tiles.replaceChildren(
      tile('Hosts', hosts.length),
      tile('Up', up, up ? 'up' : null),
      tile('Down', hosts.length - up, hosts.length - up ? 'down' : null),
      tile('Firing alerts', firing, firing ? 'firing' : null),
    );
    if (!hosts.length) {
      body.replaceChildren(h('div', { class: 'card empty-state' },
        h('h2', null, 'No hosts yet'),
        h('p', null, 'Run the agent on a server and it shows up here within ten seconds.'),
        h('pre', null, `loggingcamp agent \\\n  --server ${location.origin} \\\n  --api-key $LOGGINGCAMP_API_KEY`)));
      return;
    }

    const shown = hosts.filter((x) => !filter || [x.name, x.meta.os, ...Object.entries(x.tags || {}).map(([k, v]) => `${k}:${v}`)]
      .join(' ').toLowerCase().includes(filter));
    const rows = shown.map((x) => {
      const go = () => { location.hash = '#/host/' + encodeURIComponent(x.name); };
      const cpus = x.meta.cpus || 0;
      const load = x.stats['load.1'];
      return h('tr', { onclick: go },
        h('td', null, x.status === 'up' ? status('up', 'Up') : status('down', 'Down')),
        h('td', null,
          h('a', { class: 'hostname', href: '#/host/' + encodeURIComponent(x.name), onclick: (e) => e.stopPropagation() }, x.name),
          h('div', { class: 'os' }, x.meta.os || '')),
        h('td', null, h('span', { class: 'chips' }, Object.entries(x.tags || {}).map(([k, v]) => h('span', { class: 'chip' }, `${k}:${v}`)))),
        h('td', null, meter(x.stats['cpu.usage_pct'])),
        h('td', null, meter(x.stats['mem.used_pct'])),
        h('td', null, meter(x.stats['disk.used_pct'], 'pct', 80, 90)),
        h('td', { class: 'num' }, load == null ? '–' : fmt(load, 'num'), cpus ? h('span', { class: 'muted' }, ` / ${cpus} cores`) : null),
        h('td', null, sparkline(spark.get(x.name))),
        h('td', null, x.alerts ? status('firing', `${x.alerts} firing`) : h('span', { class: 'muted' }, 'None')),
        h('td', { class: 'muted' }, ago(x.last_seen)));
    });
    body.replaceChildren(h('div', { class: 'card table-wrap' },
      h('table', { class: 'hosts' },
        h('thead', null, h('tr', null, ['Status', 'Host', 'Tags', 'CPU', 'Memory', 'Disk (fullest)', 'Load', 'CPU, last hour', 'Alerts', 'Last seen'].map((t) => h('th', null, t)))),
        h('tbody', null, rows.length ? rows : h('tr', null, h('td', { colspan: 10, class: 'muted' }, 'No hosts match the filter.'))))));
  }

  return {
    nav: 'hosts',
    destroy() { pinned.forEach((x) => x.chart.destroy()); },
    async refresh() {
      const [hosts, cpu, pins, lic] = await Promise.all([
        api('/api/v1/hosts'),
        api('/api/v1/query?' + q({ metric: 'cpu.usage_pct', range: '1h', step: 60 })),
        api('/api/v1/pins'),
        api('/api/v1/license'),
      ]);
      drawLicense(lic);
      const spark = new Map(cpu.series.map((x) => [x.group.host, x.points]));
      const firing = hosts.reduce((n, x) => n + x.alerts, 0);
      last = [hosts, spark, firing];
      draw(...last);
      await drawPins(pins.pins);
    },
  };
}

// Panels on the host page. label(series) names each line.
const HOST_PANELS = [
  { title: 'CPU', unit: 'pct', lines: [
    ['cpu.usage_pct', () => 'Total'], ['cpu.user_pct', () => 'User'], ['cpu.system_pct', () => 'System'],
    ['cpu.iowait_pct', () => 'I/O wait'], ['cpu.steal_pct', () => 'Steal']] },
  { title: 'Load average', unit: 'num', lines: [['load.1', () => '1 min'], ['load.5', () => '5 min'], ['load.15', () => '15 min']] },
  { title: 'Memory and swap used', unit: 'pct', lines: [['mem.used_pct', () => 'Memory'], ['swap.used_pct', () => 'Swap']] },
  { title: 'Disk space used', unit: 'pct', lines: [['disk.used_pct', (g) => g.mount]] },
  { title: 'Disk throughput', unit: 'bps', lines: [
    ['diskio.read_bytes_per_s', (g) => g.device + ' read'], ['diskio.write_bytes_per_s', (g) => g.device + ' write']] },
  { title: 'Network', unit: 'bps', lines: [
    ['net.rx_bytes_per_s', (g) => g.iface + ' in'], ['net.tx_bytes_per_s', (g) => g.iface + ' out']] },
];

function hostView(name, params, main, toolbar) {
  document.title = name + ' · Logging Camp';
  // A fixed window, from a log line ("at") or a zoomed log search.
  const at = Number(params.get('at')) || null;
  let fixed = at ? { from: at - 1800, to: at + 1800 } : null;
  if (Number(params.get('from')) && Number(params.get('to'))) fixed = { from: Number(params.get('from')), to: Number(params.get('to')) };
  const goLive = () => { fixed = null; history.replaceState(null, '', '#/host/' + encodeURIComponent(name)); drawZoom(); refresh(); };
  toolbar.append(rangePicker(goLive));
  const head = h('div', { class: 'card host-head' });
  const zoomBar = h('div', { class: 'zoom', hidden: true });
  const grid = h('div', { class: 'panels' });
  main.append(h('a', { class: 'crumb', href: '#/' }, '← All hosts'), h('div', { style: 'height:8px' }), head, zoomBar, grid);
  const span = () => fixed ? { from: fixed.from, to: fixed.to } : { range: rangeSeconds() + 's' };

  // Clicking a chart opens this host's logs around that moment.
  const logsAt = (t, half = 150) => {
    location.hash = '#/logs?' + q({ host: name, from: Math.floor(t - half), to: Math.ceil(t + half) });
  };
  const panels = HOST_PANELS.map((p) => {
    const nowEl = h('div', { class: 'now' });
    const card = h('section', { class: 'card panel' },
      h('div', { class: 'head' }, h('div', null, h('h3', null, p.title)), nowEl));
    grid.append(card);
    const chart = new LineChart(card, { unit: p.unit, onPick: (t) => logsAt(t, Math.max(chart.range?.step || 0, 300) / 2) });
    chart.marker = at;
    return { ...p, card, nowEl, chart };
  });

  // The host's logs: volume by level, and the most common problems.
  const logSub = h('div', { class: 'sub' });
  const logLegend = h('div', { class: 'vol-legend' });
  const problems = h('div', { class: 'problems' });
  const logCard = h('section', { class: 'card panel wide host-logs' },
    h('div', { class: 'head' }, h('div', null, h('h3', null, 'Logs'), logSub), logLegend));
  const volume = new VolumeChart(logCard, (from, to) => { location.hash = '#/logs?' + q({ host: name, from, to }); });
  logCard.append(problems);
  grid.prepend(logCard);

  function drawZoom() {
    zoomBar.hidden = !fixed;
    if (!fixed) return;
    const f = new Date(fixed.from * 1000), t = new Date(fixed.to * 1000);
    fill(zoomBar,
      h('span', null, `Showing ${dayFmt.format(f)} ${minuteFmt.format(f)} – ${minuteFmt.format(t)}`, at ? ` around a log line at ${clockFmt.format(new Date(at * 1000))}` : ''),
      h('button', { class: 'btn', type: 'button', onclick: goLive }, `Back to the last ${app.range}`));
  }
  drawZoom();

  async function drawLogs() {
    const f = { host: name, ...span() };
    const [hist, pats] = await Promise.all([
      api('/api/v1/logs/histogram?' + q(f)),
      api('/api/v1/logs/patterns?' + q({ ...f, level: 'error,warn', limit: 4 })),
    ]);
    volume.setData(hist);
    const [errs, warns, rest] = volume.totals();
    const all = errs + warns + rest;
    logCard.hidden = all === 0 && !logCard.dataset.seen;
    if (all) logCard.dataset.seen = '1';
    logSub.textContent = `${countFmt.format(all)} lines, counted per ${fmtDuration(hist.step)}`;
    fill(logLegend, VOLUME.map((g, i) => h('span', null, h('i', { class: 'key sq', style: `background:${g.color}` }), `${g.label} ${countFmt.format([errs, warns, rest][i])}`)),
      h('a', { href: '#/logs?' + q({ host: name, ...(fixed || {}) }) }, 'Open in Logs →'));
    const fromTo = fixed || {};
    fill(problems, pats.patterns.length
      ? [h('div', { class: 'problems-title' }, 'Most common errors and warnings'),
        ...pats.patterns.map((p) => h('a', { class: 'problem lv-' + (p.level || 'other'), href: '#/logs?' + q({ host: name, q: 'pattern:' + p.id, ...fromTo }) },
          h('b', null, countFmt.format(p.count)), p.new ? h('span', { class: 'badge-new' }, 'New') : null, templateEl(p.template)))]
      : all ? h('p', { class: 'muted' }, 'No errors or warnings in this time range.') : null);
    // Errors along the bottom of every metric chart.
    const col = hist.levels.indexOf('error') + 1;
    const marks = { step: hist.step, buckets: hist.buckets.map((b) => [b[0], b[col]]) };
    panels.forEach((p) => p.chart.setMarks(marks));
  }

  let armed = null;
  const remove = h('button', {
    class: 'btn danger', type: 'button',
    onclick: async () => {
      if (!remove.hasAttribute('data-armed')) {
        remove.setAttribute('data-armed', '');
        remove.textContent = 'Click again to remove';
        armed = setTimeout(() => { remove.removeAttribute('data-armed'); remove.textContent = 'Remove host'; }, 4000);
        return;
      }
      clearTimeout(armed);
      try {
        await api('/api/v1/hosts/' + encodeURIComponent(name), { method: 'DELETE' });
        location.hash = '#/';
      } catch (err) { banner(main, err); }
    },
  }, 'Remove host');

  function drawHead(x) {
    const m = x.meta || {};
    fill(head,
      h('div', null, h('h1', null, x.name)),
      x.status === 'up' ? status('up', 'Up') : status('down', `Down, last seen ${ago(x.last_seen)}`),
      x.alerts ? h('a', { href: '#/alerts' }, status('firing', `${x.alerts} firing`)) : null,
      h('div', { class: 'meta' },
        m.os ? h('span', null, m.os) : null,
        m.kernel ? h('span', null, 'Kernel ', h('span', { class: 'mono' }, m.kernel)) : null,
        m.cpus ? h('span', null, `${m.cpus} cores`) : null,
        m.uptime_seconds ? h('span', null, 'Up ' + fmtDuration(m.uptime_seconds)) : null,
        m.agent_version ? h('span', null, 'Agent ' + m.agent_version) : null),
      h('span', { class: 'chips' }, Object.entries(x.tags || {}).map(([k, v]) => h('span', { class: 'chip' }, `${k}:${v}`))),
      h('div', { class: 'grow' }),
      h('a', { class: 'btn', href: '#/logs?host=' + encodeURIComponent(x.name) }, 'Logs'),
      remove);
  }

  return {
    nav: 'hosts',
    destroy() { panels.forEach((p) => p.chart.destroy()); volume.destroy(); clearTimeout(armed); },
    async refresh() {
      const hostP = api('/api/v1/hosts/' + encodeURIComponent(name));
      const logsP = drawLogs().catch(() => {}); // logs are a bonus here
      const results = await Promise.all(panels.map((p) => Promise.all(p.lines.map(([metric]) =>
        api('/api/v1/query?' + q({ metric, host: name, ...span() }))))));
      let x;
      try { x = await hostP; } catch (err) {
        if (err instanceof HTTPError) {
          head.replaceChildren(h('div', null, h('h1', null, name), h('p', { class: 'muted' }, 'This host isn’t reporting to Logging Camp.')));
          grid.replaceChildren();
          return;
        }
        throw err;
      }
      drawHead(x);
      panels.forEach((p, i) => {
        const series = [];
        let range = null;
        results[i].forEach((res, j) => {
          range = range || res;
          const label = p.lines[j][1];
          for (const sr of res.series) {
            series.push({ key: p.lines[j][0] + '|' + JSON.stringify(sr.group), label: label(sr.group), points: sr.points });
          }
        });
        p.chart.setData(series, { from: range.from, to: range.to, step: range.step });
        const first = p.chart.series[0];
        p.nowEl.textContent = first && first.last != null ? fmt(first.last, p.unit) : '';
        p.nowEl.title = first ? first.label + ', latest' : '';
      });
      const r0 = results[0]?.[0];
      if (r0) {
        const evts = await loadEvents(r0.from, r0.to, name);
        panels.forEach((p) => p.chart.setEvents(evts));
        volume.setEvents(evts);
      }
      await logsP;
    },
  };
}

// querySeries turns a /query response into chart series, one per group.
function querySeries(res, metric) {
  return res.series.map((sr) => {
    const label = Object.entries(sr.group).map(([k, v]) => (k === 'host' ? v : `${k}:${v}`)).join(' · ') || metric;
    return { key: JSON.stringify(sr.group), label, points: sr.points };
  });
}

// statSeries turns a /logs/stats response into chart series, scaled to the
// field's unit.
function statSeries(res, fn, field, u) {
  return res.series.map((sr) => ({
    key: sr.group, label: sr.group || chartLabel(fn, field, ''),
    points: sr.points.flatMap((v, i) => (v == null ? [] : [[res.from + i * res.step, v * u.scale]])),
  }));
}

// pinButton pins the chart get() describes to the Hosts page.
function pinButton(get) {
  const label = (text) => fill(btn, icon('pin'), text);
  const btn = h('button', { class: 'btn pin-btn', type: 'button', title: 'Pin this chart to the Hosts page' });
  label('Pin');
  btn.addEventListener('click', async () => {
    const pin = get();
    if (!pin) return;
    btn.disabled = true;
    try {
      await api('/api/v1/pins', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(pin) });
      label('Pinned to Hosts');
    } catch (e) {
      label('Can’t pin: ' + e.message);
    }
    setTimeout(() => { label('Pin'); btn.disabled = false; }, 2500);
  });
  return btn;
}

function exploreView(params, main, toolbar) {
  document.title = 'Explore · Logging Camp';
  const state = {
    metric: params.get('metric') || 'cpu.usage_pct',
    host: params.get('host') || '',
    tag: params.get('tag') || '',
    agg: params.get('agg') || 'avg',
    by: params.get('by') ?? 'host',
  };
  const list = h('datalist', { id: 'metric-list' });
  const metricIn = h('input', { list: 'metric-list', value: state.metric, 'aria-label': 'Metric', style: 'width:240px', spellcheck: 'false' });
  const hostIn = h('input', { value: state.host, placeholder: 'all, or web-*', 'aria-label': 'Host filter', style: 'width:150px', spellcheck: 'false' });
  const tagIn = h('input', { value: state.tag, placeholder: 'key:value', 'aria-label': 'Tag filter', style: 'width:150px', spellcheck: 'false' });
  const aggSel = h('select', { 'aria-label': 'Aggregation' }, ['avg', 'max', 'min', 'sum'].map((a) => h('option', { value: a, selected: a === state.agg }, a)));
  const bySel = h('select', { 'aria-label': 'Group by' });

  function syncBy(tagKeys) {
    const opts = [['', 'Each series'], ['host', 'Host'], ...tagKeys.map((k) => [k, k]), ['all', 'Everything']];
    if (!opts.some(([v]) => v === state.by)) opts.push([state.by, state.by]);
    bySel.replaceChildren(...opts.map(([v, l]) => h('option', { value: v, selected: v === state.by }, l)));
  }

  const apply = () => {
    Object.assign(state, { metric: metricIn.value.trim(), host: hostIn.value.trim(), tag: tagIn.value.trim(), agg: aggSel.value, by: bySel.value });
    history.replaceState(null, '', '#/explore?' + q(state));
    refresh();
  };
  for (const el of [metricIn, hostIn, tagIn]) el.addEventListener('change', apply);
  aggSel.addEventListener('change', apply);
  bySel.addEventListener('change', apply);

  toolbar.append(
    rangePicker(() => refresh()),
    h('label', { class: 'field' }, 'Metric', metricIn, list),
    h('label', { class: 'field' }, 'Host', hostIn),
    h('label', { class: 'field' }, 'Tag', tagIn),
    h('label', { class: 'field' }, 'Aggregate', aggSel),
    h('label', { class: 'field' }, 'Group by', bySel));

  const title = h('h3');
  const sub = h('div', { class: 'sub' });
  const pin = pinButton(() => state.metric && {
    kind: 'metric',
    title: [state.agg, state.metric, state.host && 'on ' + state.host, state.tag, state.by && state.by !== 'all' && 'by ' + state.by].filter(Boolean).join(' '),
    params: { metric: state.metric, host: state.host, tag: state.tag, agg: state.agg, by: state.by },
  });
  const card = h('section', { class: 'card panel wide' }, h('div', { class: 'head' }, h('div', null, title, sub), pin));
  main.append(card);
  let chart = null;
  let metrics = [];

  return {
    nav: 'explore',
    destroy() { chart?.destroy(); },
    async refresh() {
      if (!metrics.length) {
        metrics = await api('/api/v1/metrics');
        list.replaceChildren(...metrics.map((m) => h('option', { value: m.name })));
      }
      const info = metrics.find((m) => m.name === state.metric);
      syncBy(info?.tag_keys || []);
      const unit = unitFor(state.metric);
      if (!chart || chart.unit !== unit) {
        chart?.destroy();
        card.querySelectorAll('.chart, .legend, .note').forEach((el) => el.remove());
        chart = new LineChart(card, { unit, height: 320 });
      }
      title.textContent = state.metric || 'Pick a metric';
      if (!state.metric) return;
      const res = await api('/api/v1/query?' + q({
        metric: state.metric, host: state.host, tag: state.tag || null, agg: state.agg, range: rangeSeconds() + 's',
        by: state.by === '' ? null : state.by,
      }));
      sub.textContent = `${state.agg} per ${fmtDuration(res.step)}` + (info ? ` · ${info.series} series reporting` : ' · no series with this name yet');
      chart.setData(querySeries(res, state.metric), res);
      chart.setEvents(await loadEvents(res.from, res.to, exactHost(state.host)));
    },
  };
}

const OP_WORDS = { '>': 'More than', '>=': 'At least', '<': 'Fewer than', '<=': 'At most', '==': 'Exactly', '!=': 'Other than' };

// logCondition reads a log alert in words: More than 20 lines matching
// status:>=500 in 5m.
function logCondition(op, threshold, query, window, href) {
  return h('span', null, `${OP_WORDS[op] || op} ${countFmt.format(threshold)} line${threshold === 1 ? '' : 's'} matching `,
    h('a', { href, class: 'mono', title: query }, shortQuery(query) || 'anything'), ` in ${window}`);
}

// shortQuery shows a long list of pattern IDs as its first and a count.
function shortQuery(query) {
  return (query || '').replace(/\b(pattern:[0-9a-f]{8})((?:,[0-9a-f]{8}){2,})/g, (_, first, rest) => `${first} +${rest.split(',').length - 1} more`);
}

// ---------- uptime ----------

const CHECK_EVERY = [[30, 'Every 30 seconds'], [60, 'Every minute'], [300, 'Every 5 minutes'], [900, 'Every 15 minutes']];

const fmtPct = (v) => (v == null ? '–' : v >= 99.995 ? '100%' : trim(v, v >= 99 ? 2 : 1) + '%');
const fmtMs = (v) => (v == null ? '–' : v >= 1000 ? trim(v / 1000, 2) + ' s' : v >= 10 ? Math.round(v) + ' ms' : v >= 1 ? trim(v, 1) + ' ms' : '<1 ms');

function uptimeView(main, toolbar) {
  document.title = 'Uptime · Logging Camp';
  let editing = null; // the check in the form; {} for a new one
  let last = null; // the latest /checks response
  let chart = null;
  let view;

  const addBtn = h('button', { class: 'btn primary', type: 'button' }, 'Add check');
  addBtn.addEventListener('click', () => { editing = {}; drawForm(); });
  toolbar.append(rangePicker(() => refresh()), h('span', { class: 'grow' }), addBtn);
  const formSlot = h('div');
  const list = h('div');
  const chartCard = h('section', { class: 'card panel wide uptime-chart' },
    h('div', { class: 'head' }, h('div', null, h('h3', null, 'Response time'), h('div', { class: 'sub' }, 'Average per bar, as seen from the Logging Camp server'))));
  main.append(formSlot, list, chartCard);

  function drawForm() {
    if (!editing) { formSlot.replaceChildren(); return; }
    const c = editing;
    const name = h('input', { value: c.name || '', required: true, maxlength: 100, placeholder: 'Shop homepage' });
    const url = h('input', { class: 'mono', value: c.url || '', required: true, placeholder: 'https://shop.example/health or tcp://db:5432' });
    const every = h('select', null, CHECK_EVERY.map(([v, label]) => h('option', { value: v, selected: v === (c.every || 60) }, label)));
    const expect = h('input', { type: 'number', min: 100, max: 599, value: c.expect || '', placeholder: 'any below 400' });
    const contains = h('input', { value: c.contains || '', maxlength: 200, placeholder: 'optional' });
    const err = h('p', { class: 'form-error', role: 'alert' });
    const save = h('button', { class: 'btn primary', type: 'submit' }, c.id ? 'Save' : 'Add check');
    const cancel = h('button', { class: 'btn', type: 'button', onclick: () => { editing = null; drawForm(); } }, 'Cancel');
    const del = c.id && h('button', {
      class: 'btn danger', type: 'button',
      onclick: (e) => confirmClick(e, async () => {
        try {
          await api('/api/v1/checks/' + c.id, { method: 'DELETE' });
          editing = null;
          drawForm();
          refresh();
        } catch (e2) { err.textContent = e2.message; }
      }),
    }, 'Delete');
    const form = h('form', { class: 'card check-form', 'aria-label': c.id ? 'Edit check' : 'Add check' },
      h('h3', null, c.id ? `Edit ${c.name}` : 'Add an uptime check'),
      h('div', { class: 'check-fields' },
        h('label', null, h('span', null, 'Name'), name),
        h('label', { class: 'wide' }, h('span', null, 'URL'), url),
        h('label', null, h('span', null, 'How often'), every),
        h('label', null, h('span', null, 'Expected status'), expect),
        h('label', null, h('span', null, 'Must contain'), contains)),
      h('p', { class: 'muted hint' }, 'The server requests the URL, or opens a TCP connection for tcp://. Two failures in a row fire the Check failing alert. HTTPS certificates are watched too.'),
      err,
      h('div', { class: 'form-actions' }, save, cancel, h('span', { class: 'grow' }), del));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      save.disabled = true;
      try {
        await api('/api/v1/checks' + (c.id ? '/' + c.id : ''), {
          method: c.id ? 'PUT' : 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ name: name.value, url: url.value, every: +every.value, expect: +expect.value || 0, contains: contains.value }),
        });
        editing = null;
        drawForm();
        refresh();
      } catch (e2) {
        err.textContent = e2.message;
        save.disabled = false;
      }
    });
    formSlot.replaceChildren(form);
    (c.id ? url : name).focus();
  }

  // strip draws a check's runs as one bar per bucket, oldest first.
  function strip(c, res) {
    const el = h('div', { class: 'strip', role: 'img', 'aria-label': `${fmtPct(c.uptime)} of runs passed` });
    c.buckets.forEach((b, i) => {
      const t = res.from + i * res.step;
      const n = b.up + b.down;
      const kind = !n ? 'none' : !b.down ? 'up' : !b.up ? 'down' : 'mixed';
      const when = `${whenFmt(t)}–${timeFmt.format(new Date((t + res.step) * 1000))}`;
      el.append(h('i', { class: kind, title: n ? `${when}: ${b.up} of ${n} passed` : `${when}: no runs` }));
    });
    return el;
  }

  function row(c, res) {
    const l = c.last;
    const state = !l ? status('pending', 'Waiting') : l.ok ? status('up', 'Up') : status('down', 'Down');
    const certDays = l?.cert_expires ? (l.cert_expires - Date.now() / 1000) / 86400 : null;
    const edit = h('button', { class: 'btn check-edit', type: 'button', 'aria-label': 'Edit ' + c.name, onclick: () => { editing = c; drawForm(); } }, 'Edit');
    return h('li', { class: 'check' },
      h('div', { class: 'check-state' }, state),
      h('div', { class: 'check-name' }, h('span', { class: 'what' }, c.name), h('span', { class: 'mono muted' }, c.url)),
      strip(c, res),
      h('div', { class: 'check-num check-up' }, h('b', null, fmtPct(c.uptime)), h('span', null, 'up')),
      h('div', { class: 'check-num check-avg' }, h('b', null, fmtMs(c.avg_ms)), h('span', null, 'average')),
      edit,
      (l && !l.ok) || (certDays != null && certDays < 30)
        ? h('div', { class: 'check-note' },
          l && !l.ok ? h('span', null, l.error) : null,
          certDays != null && certDays < 30 ? h('span', { class: 'chip' + (certDays < 14 ? ' warn-chip' : '') }, `Certificate ends in ${fmtDuration(certDays * 86400)}`) : null,
          h('span', { class: 'muted' }, 'checked ' + ago(l.ts)))
        : null);
  }

  function draw(res) {
    last = res;
    if (!res.checks.length) {
      fill(list, h('div', { class: 'card empty-state' },
        h('h2', null, 'No uptime checks yet'),
        h('p', null, 'Add a URL and the server checks it every minute. You get an alert when it fails twice in a row, or when its certificate is about to end.')));
      chartCard.hidden = true;
      return;
    }
    fill(list, h('ul', { class: 'card list checks' }, res.checks.map((c) => row(c, res))));
    chartCard.hidden = false;
    chart ??= new LineChart(chartCard, { unit: 'secs', height: 200 });
    const range = { from: res.from, to: res.from + res.step * res.checks[0].buckets.length, step: res.step };
    chart.setData(res.checks.map((c) => ({
      key: String(c.id), label: c.name,
      points: c.buckets.flatMap((b, i) => (b.up + b.down ? [[res.from + i * res.step, b.ms / 1000]] : [])),
    })), range);
    loadEvents(range.from, range.to, null).then((evts) => chart.setEvents(evts));
  }

  view = {
    nav: 'uptime',
    destroy() { chart?.destroy(); },
    async refresh() {
      draw(await api('/api/v1/checks?' + q({ range: rangeSeconds() + 's' })));
    },
  };
  return view;
}

// MUTE_FOR are the choices for muting a rule. Longer belongs in the rule.
const MUTE_FOR = [['1h', 'for 1 hour'], ['4h', 'for 4 hours'], ['24h', 'for 1 day'], ['168h', 'for 1 week']];

// whenFmt shows a time, with the day when it isn't today.
function whenFmt(ts) {
  const d = new Date(ts * 1000);
  return sameDay(d, new Date()) ? timeFmt.format(d) : `${dayFmt.format(d)}, ${timeFmt.format(d)}`;
}

// quietNote says a search's patterns have had no lines for a day, given
// the newest one in ms (0 when none is stored). The app may have changed
// how it writes the line.
function quietNote(last, short) {
  const text = last ? `No lines with this pattern since ${whenFmt(last / 1000)}` : 'No lines with this pattern are stored';
  return h('span', {
    class: 'quiet-note',
    title: "If that's unexpected, the app may have changed how it writes this line. Open the search and pick the pattern again from a recent line.",
  }, short ? (last ? `no lines since ${whenFmt(last / 1000)}` : 'no lines stored') : text);
}

// splitNote says an upgrade split a saved search's pattern into several,
// at ts in unix seconds. Saving the search again clears it.
function splitNote(ts) {
  return h('span', {
    class: 'quiet-note',
    title: 'The search now names each new pattern its lines fell into. A new kind of line that would have joined the old pattern, such as a route not seen yet, matches none of them.',
  }, `An upgrade on ${dayFmt.format(new Date(ts * 1000))} split this pattern. Check the search, then save it again.`);
}

function alertsView(main) {
  document.title = 'Alerts · Logging Camp';
  const body = h('div');
  main.append(body);
  let testNote = null; // how the last test message went
  let errNote = null; // why muting or unmuting failed
  let view;

  // change runs a mute or unmute, then shows the result.
  const change = async (req) => {
    try {
      await req;
      errNote = null;
    } catch (e) {
      errNote = e.message;
    }
    view.refresh();
  };
  const mute = (rule, host, dur) => change(api('/api/v1/silences',
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ rule, host, for: dur }) }));
  // muteMenu mutes a rule on one host, or everywhere without one.
  const muteMenu = (rule, host) => {
    const sel = h('select', { class: 'btn mute', 'aria-label': `Mute ${rule}${host ? ' on ' + host : ''}` },
      h('option', { value: '' }, 'Mute…'), MUTE_FOR.map(([v, label]) => h('option', { value: v }, label)));
    sel.addEventListener('change', () => { if (sel.value) { sel.blur(); mute(rule, host, sel.value); } });
    return sel;
  };
  const mutedChip = (until) => h('span', { class: 'chip muted-chip' }, icon('muted'), 'Muted until ' + whenFmt(until));

  const sendTest = async (btn) => {
    btn.disabled = true;
    try {
      const { results } = await api('/api/v1/alerts/test', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
      const ok = results.filter((r) => !r.error).map((r) => r.to);
      const bad = results.filter((r) => r.error).map((r) => `${r.to} failed: ${r.error}`);
      testNote = [ok.length ? `Test sent to ${ok.join(', ')}.` : '', ...bad].filter(Boolean).join(' ');
    } catch (e) {
      testNote = 'Test failed: ' + e.message;
    }
    view.refresh();
  };

  view = {
    nav: 'alerts',
    async refresh() {
      // A rebuild would close a menu someone has open.
      if (document.activeElement?.tagName === 'SELECT' && body.contains(document.activeElement)) return;
      const [a, hist] = await Promise.all([api('/api/v1/alerts'), api('/api/v1/alerts/history?range=168h')]);
      const ruleMuted = (rule) => Math.max(0, ...a.silences.filter((x) => x.rule === rule && !x.host).map((x) => x.until));
      const muteCell = (rule) => {
        const until = ruleMuted(rule);
        return h('td', { class: 'mute-cell' }, until ? mutedChip(until) : muteMenu(rule, ''));
      };
      // tail keeps the mute menu and the duration together when a row wraps.
      const tail = (x) => h('span', { class: 'row-end' },
        x.muted_until ? mutedChip(x.muted_until) : muteMenu(x.rule, x.host),
        h('span', { class: 'muted' }, 'for ' + fmtDuration(Date.now() / 1000 - x.since)));

      const active = a.active.length
        ? h('ul', { class: 'card list' }, a.active.map((x) => {
          if (x.kind === 'check') {
            const detail = x.rule === 'Certificate expiring'
              ? `Certificate ends in ${fmtDuration(x.value * 86400)}`
              : `${x.error || 'Failing'}, ${x.value} times in a row`;
            return h('li', null,
              x.state === 'firing' ? status('firing', 'Firing') : status('pending', 'Pending'),
              h('span', { class: 'what' }, x.rule),
              h('a', { href: '#/uptime' }, x.host),
              h('span', { class: 'mono muted' }, x.target),
              h('span', { class: 'muted' }, detail),
              tail(x));
          }
          if (x.kind === 'logs') {
            return h('li', null,
              x.state === 'firing' ? status('firing', 'Firing') : status('pending', 'Pending'),
              h('span', { class: 'what' }, x.rule),
              h('a', { href: x.link, class: 'mono' }, x.query || 'all logs'),
              x.host ? h('span', { class: 'chip' }, 'host ' + x.host) : null,
              h('span', { class: 'muted' }, `${countFmt.format(x.value)} line${x.value === 1 ? '' : 's'} in the last ${x.window} (${x.op} ${countFmt.format(x.threshold)})`),
              tail(x));
          }
          const tags = Object.entries(x.tags || {}).map(([k, v]) => `${k}:${v}`).join(', ');
          const detail = x.rule === 'Host down'
            ? `No data for ${fmtDuration(x.value)}`
            : `${x.metric} is ${fmt(x.value, unitFor(x.metric))} (${x.op} ${fmt(x.threshold, unitFor(x.metric))})`;
          return h('li', null,
            x.state === 'firing' ? status('firing', 'Firing') : status('pending', 'Pending'),
            h('span', { class: 'what' }, x.rule),
            h('a', { href: '#/host/' + encodeURIComponent(x.host) }, x.host),
            tags ? h('span', { class: 'chip' }, tags) : null,
            h('span', { class: 'muted' }, detail),
            tail(x));
        }))
        : h('div', { class: 'card empty-state' }, h('h2', null, 'All quiet'), h('p', null, 'Nothing is firing or pending.'));

      const silences = a.silences.length && h('ul', { class: 'card list' }, a.silences.map((x) => {
        const btn = h('button', { class: 'btn', type: 'button' }, 'Unmute');
        btn.addEventListener('click', () => {
          btn.disabled = true;
          change(api('/api/v1/silences/' + x.id, { method: 'DELETE' }));
        });
        return h('li', null, icon('muted'), h('span', { class: 'what' }, x.rule),
          h('span', { class: 'muted' }, x.host ? 'on ' + x.host : 'on every host'),
          h('span', { class: 'grow' }), h('span', { class: 'muted' }, 'until ' + whenFmt(x.until)), btn);
      }));

      const rules = h('div', { class: 'card table-wrap' }, h('table', { class: 'rules' },
        h('thead', null, h('tr', null, ['Rule', 'Condition', 'For', 'Scope'].map((t) => h('th', null, t)), h('th', null, h('span', { class: 'sr-only' }, 'Mute')))),
        h('tbody', null,
          h('tr', null, h('td', null, 'Host down'), h('td', { class: 'muted' }, `No data for longer than ${a.host_down_after}`), h('td', null, '–'), h('td', { class: 'muted' }, 'All hosts'), muteCell('Host down')),
          a.checks ? [
            h('tr', null, h('td', null, 'Check failing'), h('td', { class: 'muted' }, 'An uptime check fails twice in a row'), h('td', null, '–'),
              h('td', { class: 'muted' }, h('a', { href: '#/uptime' }, 'Uptime checks')), muteCell('Check failing')),
            h('tr', null, h('td', null, 'Certificate expiring'), h('td', { class: 'muted' }, 'An HTTPS certificate ends within 14 days'), h('td', null, '–'),
              h('td', { class: 'muted' }, h('a', { href: '#/uptime' }, 'HTTPS checks')), muteCell('Certificate expiring')),
          ] : null,
          a.rules.map((r) => h('tr', null,
            h('td', null, r.name),
            h('td', null, r.logs
              ? logCondition(r.op, r.threshold, r.logs, fmtDuration(r.window / 1e9), '#/logs?' + q({ q: r.logs, host: r.host }))
              : h('span', { class: 'mono' }, `${r.metric} ${r.op} ${r.threshold}`)),
            h('td', null, r.for ? fmtDuration(r.for / 1e9) : 'Immediately'),
            h('td', { class: 'muted' }, [r.host ? `host ${r.host}` : 'All hosts', ...Object.entries(r.tags || {}).map(([k, v]) => `${k}:${v}`)].join(', ')),
            muteCell(r.name))),
          a.searches.map((ss) => h('tr', null,
            h('td', null, ss.name, h('span', { class: 'chip saved-chip', title: 'Set up from the Logs page' }, 'saved search')),
            h('td', null, logCondition(ss.alert.op, ss.alert.threshold, ss.q, ss.alert.window,
              '#/logs?' + q({ q: ss.q, host: ss.host, source: ss.source, level: ss.level, view: ss.view })),
            ss.quiet ? quietNote(ss.quiet.last) : null, ss.split ? splitNote(ss.split) : null),
            h('td', null, 'Immediately'),
            h('td', { class: 'muted' }, [ss.host ? `host ${ss.host}` : 'All hosts', ss.source && `source ${ss.source}`, ss.level && `level ${ss.level}`].filter(Boolean).join(', ')),
            muteCell(ss.name))))));

      const past = hist.incidents.length
        ? h('div', { class: 'card table-wrap' }, h('table', { class: 'rules history' },
          h('thead', null, h('tr', null, ['', 'Rule', 'Where', 'Fired', 'Lasted'].map((t) => h('th', null, t)))),
          h('tbody', null, hist.incidents.map((x) => {
            const d = x.detail || {};
            const where = d.kind === 'logs' ? h('a', { href: d.link, class: 'mono', title: d.query }, shortQuery(d.query) || 'all logs')
              : d.kind === 'check' ? h('a', { href: '#/uptime' }, x.host)
                : h('a', { href: '#/host/' + encodeURIComponent(x.host) }, x.host);
            return h('tr', null,
              h('td', null, x.resolved ? h('span', { class: 'muted' }, 'Resolved') : status('firing', 'Firing')),
              h('td', null, x.rule, x.muted ? h('span', { class: 'chip saved-chip', title: 'Fired while muted, so no message was sent' }, 'muted') : null),
              h('td', null, where),
              h('td', { class: 'muted' }, whenFmt(x.fired)),
              h('td', { class: 'muted' }, x.resolved ? fmtDuration(x.resolved - x.fired) : fmtDuration(Date.now() / 1000 - x.fired) + ' so far'));
          }))))
        : h('div', { class: 'card empty-state' }, h('p', null, 'Nothing fired in the last 7 days.'));

      const dests = a.destinations;
      const testBtn = h('button', { class: 'btn', type: 'button' }, 'Send a test');
      testBtn.addEventListener('click', () => sendTest(testBtn));
      fill(body,
        errNote ? h('p', { class: 'form-error', role: 'alert' }, errNote) : null,
        h('h2', { class: 'section-title' }, `Active (${a.active.length})`), active,
        silences && [h('h2', { class: 'section-title' }, `Muted (${a.silences.length})`), silences],
        h('h2', { class: 'section-title' }, 'Rules'), rules,
        h('h2', { class: 'section-title' }, 'Last 7 days'), past,
        h('div', { class: 'alert-dests' },
          h('p', { class: 'muted' },
            dests.length ? `Alerts go to ${dests.join(', ')}.` : 'Nowhere to send alerts yet, so they only appear here and in the server log. Set alerts.slack_webhook or alerts.webhooks in the config.',
            ' Muted alerts still show here, but send nothing. To alert on log lines, search on the Logs page, then use the star to save the search with an alert.'),
          dests.length ? testBtn : null,
          testNote ? h('p', { class: 'muted', role: 'status' }, testNote) : null));
    },
  };
  return view;
}

// ---------- logs ----------

const LEVELS = [
  { key: 'error', label: 'Error', icon: 'firing' },
  { key: 'warn', label: 'Warn', icon: 'pending' },
  { key: 'info', label: 'Info' },
  { key: 'debug', label: 'Debug' },
  { key: 'other', label: 'No level' },
];

// The volume chart stacks three groups. Errors and warnings wear the
// status colors; everything else stays neutral so problems stand out.
const VOLUME = [
  { label: 'Errors', color: 'var(--critical)', levels: ['error'] },
  { label: 'Warnings', color: 'var(--warning)', levels: ['warn'] },
  { label: 'Everything else', color: 'var(--lv-rest)', levels: ['info', 'debug', 'other'] },
];

const countFmt = new Intl.NumberFormat();
// Logs use a 24-hour clock throughout, like the log lines themselves.
const clockFmt = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
const minuteFmt = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
const longFmt = new Intl.DateTimeFormat(undefined, { weekday: 'short', year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23', timeZoneName: 'short' });

// shortSource keeps the end of a long file path, which is the part that
// tells files apart: /var/www/shop/storage/logs/laravel.log -> …/logs/laravel.log
function shortSource(src) {
  if (src.length <= 24 || !src.startsWith('/')) return src;
  return '…/' + src.split('/').slice(-2).join('/');
}

function sameDay(a, b) {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
}

// logTime shows milliseconds, and the date only for lines from another day.
function logTime(ms) {
  const d = new Date(ms);
  const t = clockFmt.format(d) + '.' + String(ms % 1000).padStart(3, '0');
  return sameDay(d, new Date()) ? t : dayFmt.format(d) + ' ' + t;
}

// searchTerms pulls out the words and phrases to highlight, mirroring the
// server's search syntax. Excluded (-word) terms aren't highlighted; for a
// field filter like status:500 the value is.
function searchTerms(text) {
  const out = [];
  for (const m of text.matchAll(/(-?)"([^"]*)"|(-?)((?:[^\s"]|"[^"]*")+)/g)) {
    if (m[1] || m[3]) continue;
    const t = m[2] ?? m[4] ?? '';
    const f = !m[2] && t.match(/^([A-Za-z_@][\w.@/-]*):(.+)$/);
    if (f) {
      if (['host', 'source', 'level', 'pattern'].includes(f[1]) || /^[<>]|\.\./.test(f[2])) continue;
      out.push(t.replace(/"/g, ''));
      for (const v of f[2].startsWith('"') ? [f[2]] : f[2].split(',')) {
        const plain = v.replace(/["*]/g, '');
        if (/[\p{L}\p{N}]/u.test(plain)) out.push(plain);
      }
    } else if (/[\p{L}\p{N}]/u.test(t)) {
      out.push(t.replace(/"/g, ''));
    }
  }
  return out;
}

function highlighter(terms) {
  if (!terms.length) return null;
  const sorted = [...terms].sort((a, b) => b.length - a.length); // longest wins
  return new RegExp(sorted.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'gi');
}

// Fields shown after a line's message, most telling first. Values already
// in the message (an access log's status, say) aren't repeated.
const INLINE_FIRST = ['status', 'status_code', 'statusCode', 'method', 'path', 'uri', 'url', 'route', 'duration_ms', 'duration', 'latency', 'elapsed', 'took', 'request_time'];
const INLINE_SKIP = /^(trace_id|span_id|pid|stream|_dropped_fields|user_agent|code\.)/;
function inlineFields(l) {
  const out = [];
  for (const [k, v] of Object.entries(l.attrs || {})) {
    if (INLINE_SKIP.test(k) || v === '') continue;
    const esc = v.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    if (v.length < 200 && new RegExp(`(^|[^\\w])${esc}([^\\w]|$)`).test(l.message)) continue;
    out.push([k, v]);
  }
  const rank = (k) => { const i = INLINE_FIRST.indexOf(k); return i < 0 ? INLINE_FIRST.length : i; };
  return out.sort((a, b) => rank(a[0]) - rank(b[0])).slice(0, 8);
}

// fieldTerm writes a search term for one field value, quoting values the
// search would otherwise read as a list, range or comparison.
function fieldTerm(k, v, exclude) {
  const val = /^$|[\s",]|\.\.|^[<>]/.test(v) ? `"${v.replace(/"/g, '')}"` : v;
  return `${exclude ? '-' : ''}${k}:${val}`;
}
const FIELD_KEY = /^[A-Za-z_@][\w.@/-]*$/;

// marked splits text around matches, wrapping them in <mark>. Everything
// stays a text node, so log content is never parsed as HTML.
function marked(text, re) {
  if (!re) return [text];
  const out = [];
  let last = 0;
  for (const m of text.matchAll(re)) {
    if (!m[0]) continue;
    if (m.index > last) out.push(text.slice(last, m.index));
    out.push(h('mark', null, m[0]));
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

// VolumeChart draws log counts as stacked bars. Hovering shows the counts
// for a bucket; clicking one zooms the page to it.
class VolumeChart {
  constructor(parent, onPick) {
    this.onPick = onPick;
    this.data = null;
    this.stacks = [];
    this.events = [];
    this.hoverIdx = null;
    this.height = 120;
    this.el = h('div', { class: 'chart volume', tabindex: '0', role: 'img' });
    this.svg = s('svg', { height: this.height });
    this.tip = h('div', { class: 'tip', role: 'presentation' });
    this.el.append(this.svg, this.tip);
    parent.append(this.el);
    this.ro = new ResizeObserver(() => this.render());
    this.ro.observe(this.el);
    this.el.addEventListener('pointermove', (e) => this.showIdx(this.idxAt(e.clientX)));
    this.el.addEventListener('pointerleave', () => this.unhover());
    this.el.addEventListener('blur', () => this.unhover());
    this.el.addEventListener('click', (e) => this.pick(this.idxAt(e.clientX)));
    this.el.addEventListener('keydown', (e) => this.key(e));
  }

  destroy() { this.ro.disconnect(); }

  // data: { from, step, levels, buckets: [[ts, count per level...]] }
  setData(data) {
    this.data = data;
    const col = Object.fromEntries(data.levels.map((l, i) => [l, i + 1]));
    this.stacks = data.buckets.map((b) => ({
      ts: b[0],
      byLevel: LEVELS.map((lv) => b[col[lv.key]] || 0),
      parts: VOLUME.map((g) => g.levels.reduce((n, l) => n + (b[col[l]] || 0), 0)),
    }));
    this.render();
  }

  setEvents(events) {
    this.events = events || [];
    this.render();
  }

  totals() { return VOLUME.map((_, i) => this.stacks.reduce((n, st) => n + st.parts[i], 0)); }

  render() {
    const w = this.el.clientWidth;
    if (!w || !this.data) return;
    const H = this.height, top = 8, bottom = 22, right = 8;
    const peakTotal = Math.max(0, ...this.stacks.map((st) => st.parts[0] + st.parts[1] + st.parts[2]));
    const yt = yTicks(0, Math.max(peakTotal, 1), 'num', 3);
    const labels = yt.ticks.map((v) => fmt(v, 'num'));
    const left = Math.max(28, Math.max(...labels.map((l) => l.length)) * 6.4 + 10);
    const pw = Math.max(10, w - left - right), ph = H - top - bottom;
    const { from, step } = this.data;
    const to = from + this.stacks.length * step;
    const bw = pw / Math.max(1, this.stacks.length);
    const y = (v) => top + ph - (v / (yt.hi || 1)) * ph;
    this.geom = { left, pw, bw, top, ph };

    const svg = this.svg;
    svg.replaceChildren();
    svg.setAttribute('width', w);
    svg.setAttribute('height', H);
    const grid = s('g', { class: 'grid' });
    yt.ticks.forEach((v, i) => {
      const yy = Math.round(y(v)) + 0.5;
      if (v !== 0) grid.append(s('line', { x1: left, x2: left + pw, y1: yy, y2: yy }));
      const t = s('text', { x: left - 8, y: yy + 3.5, 'text-anchor': 'end' });
      t.textContent = labels[i];
      svg.append(t);
    });
    svg.append(grid);
    for (const tk of xTicks(from, to, pw, minuteFmt)) {
      const xx = left + ((tk.t - from) / (to - from)) * pw;
      const half = tk.label.length * 3.2;
      if (xx - half < left - 4 || xx + half > left + pw + right) continue;
      const t = s('text', { x: xx, y: H - 6, 'text-anchor': 'middle' });
      t.textContent = tk.label;
      svg.append(t);
    }

    this.hl = s('rect', { class: 'hl', y: top, height: ph, width: bw, visibility: 'hidden' });
    svg.append(this.hl);
    // A 2px gap between bars and between stacked segments, when there's room.
    const gap = bw >= 6 ? 2 : bw >= 3 ? 1 : 0;
    const bars = s('g');
    this.stacks.forEach((st, i) => {
      const x0 = left + i * bw + gap / 2, width = Math.max(1, bw - gap);
      let base = y(0);
      const segs = [];
      st.parts.forEach((n, k) => {
        if (!n) return;
        // One error in a busy minute must still show, so never thinner than 2px.
        segs.push({ k, hgt: Math.max(k < 2 ? 2 : 0.5, (n / yt.hi) * ph) });
      });
      segs.forEach((sg, j) => {
        const sep = j > 0 && sg.hgt > 4 ? 2 : 0;
        const y0 = base - sg.hgt;
        const fillC = VOLUME[sg.k].color;
        if (j === segs.length - 1) {
          // Round the top of the stack only; the bottom sits on the baseline.
          const r = Math.min(2, width / 2, sg.hgt - sep);
          const x1 = x0 + width, yb = base - sep;
          bars.append(s('path', { fill: fillC, d: `M${x0} ${yb}V${y0 + r}Q${x0} ${y0} ${x0 + r} ${y0}H${x1 - r}Q${x1} ${y0} ${x1} ${y0 + r}V${yb}Z` }));
        } else {
          bars.append(s('rect', { fill: fillC, x: x0, y: y0, width, height: sg.hgt - sep }));
        }
        base = y0;
      });
    });
    svg.append(bars);
    const base = Math.round(y(0)) + 0.5;
    svg.append(s('line', { class: 'baseline', x1: left, x2: left + pw, y1: base, y2: base }));
    drawEvents(svg, this.events, from, to, (t) => left + ((t - from) / (to - from)) * pw, top, ph);
    const [errs, warns, rest] = this.totals();
    this.el.setAttribute('aria-label', `Log volume: ${countFmt.format(errs + warns + rest)} lines, ${countFmt.format(errs)} errors, ${countFmt.format(warns)} warnings`);
    if (this.hoverIdx != null) this.showIdx(this.hoverIdx);
  }

  idxAt(clientX) {
    if (!this.geom || !this.stacks.length) return null;
    const { left, bw } = this.geom;
    const i = Math.floor((clientX - this.el.getBoundingClientRect().left - left) / bw);
    return i >= 0 && i < this.stacks.length ? i : null;
  }

  showIdx(i) {
    if (i == null) { this.unhover(); return; }
    this.hoverIdx = i;
    const st = this.stacks[i];
    const { left, bw } = this.geom;
    this.hl.setAttribute('x', left + i * bw);
    this.hl.setAttribute('visibility', 'visible');
    const start = new Date(st.ts * 1000), end = new Date((st.ts + this.data.step) * 1000);
    const swatch = (k) => h('i', { class: 'key sq', style: `background:${VOLUME[k].color}` });
    const rows = LEVELS.map((lv, j) => [lv, st.byLevel[j]]).filter(([, n]) => n > 0);
    this.tip.replaceChildren(
      h('div', { class: 't' }, `${dayFmt.format(start)} ${clockFmt.format(start)} – ${clockFmt.format(end)}`),
      ...rows.map(([lv, n]) => h('div', { class: 'row' },
        swatch(lv.key === 'error' ? 0 : lv.key === 'warn' ? 1 : 2), h('b', null, countFmt.format(n)), h('span', null, lv.label))),
      rows.length ? null : h('div', { class: 'row' }, h('span', null, 'No lines')),
    );
    eventRows(this.tip, this.events, st.ts, st.ts + this.data.step);
    if (rows.length) this.tip.append(h('div', { class: 'row hint' }, h('span', null, 'Click to zoom in')));
    this.tip.style.display = 'block';
    const tw = this.tip.offsetWidth, xx = left + (i + 0.5) * bw;
    let lx = xx + 14;
    if (lx + tw > this.el.clientWidth) lx = xx - 14 - tw;
    this.tip.style.left = Math.max(0, lx) + 'px';
    this.tip.style.top = '4px';
  }

  unhover() {
    this.hoverIdx = null;
    this.tip.style.display = 'none';
    this.hl?.setAttribute('visibility', 'hidden');
  }

  pick(i) {
    if (i == null) return;
    const st = this.stacks[i];
    if (st.parts.some((n) => n > 0)) this.onPick(st.ts, st.ts + this.data.step);
  }

  key(e) {
    if (!this.stacks.length) return;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      const i = this.hoverIdx ?? this.stacks.length - 1;
      this.showIdx(Math.max(0, Math.min(this.stacks.length - 1, i + (e.key === 'ArrowLeft' ? -1 : 1))));
    } else if (e.key === 'Enter' && this.hoverIdx != null) this.pick(this.hoverIdx);
    else if (e.key === 'Escape') this.unhover();
  }
}

const MAX_SHOWN = 1000;

// A pattern's placeholders, as logparse.Pattern writes them, and how they
// read on screen.
const PLACEHOLDERS = { '<num>': '#', '<id>': 'id', '<ip>': 'ip', '<time>': 'time', '<email>': 'email', '<*>': '…' };
function templateEl(t) {
  if (!t) return h('span', { class: 'tpl muted' }, '(no message)');
  return h('span', { class: 'tpl' }, t.split(/(<(?:num|id|ip|time|email|\*)>)/).map((part) =>
    PLACEHOLDERS[part] ? h('span', { class: 'ph', title: 'varies' }, PLACEHOLDERS[part]) : part));
}

// trendBars draws a pattern's counts across the time range as small bars.
function trendBars(counts, level) {
  const width = 90, height = 20, n = counts.length;
  const svg = s('svg', { class: 'trend lv-' + (level || 'other'), width, height, viewBox: `0 0 ${width} ${height}`, 'aria-hidden': 'true' });
  const hi = Math.max(1, ...counts);
  const bw = width / n;
  counts.forEach((c, i) => {
    if (!c) return;
    const hgt = Math.max(1.5, (c / hi) * (height - 2));
    svg.append(s('rect', { x: (i * bw + 0.5).toFixed(1), y: (height - hgt).toFixed(1), width: Math.max(1, bw - 1).toFixed(1), height: hgt.toFixed(1), rx: 1 }));
  });
  svg.append(s('line', { x1: 0, x2: width, y1: height - 0.5, y2: height - 0.5 }));
  return svg;
}

// ---------- charts from log fields ----------

const FN_LABEL = { count: 'Count', avg: 'Average', sum: 'Sum', min: 'Min', max: 'Max', p50: 'p50', p90: 'p90', p95: 'p95', p99: 'p99' };

// parseChart reads the chart= parameter: "p95:duration_ms", or "count".
function parseChart(v) {
  if (!v) return null;
  const [fn, ...rest] = v.split(':');
  return FN_LABEL[fn] ? { fn, field: rest.join(':') } : null;
}

// fieldUnit guesses a log field's unit from its name, as a chart unit and
// the factor that gets there: duration_ms becomes seconds.
function fieldUnit(key) {
  const name = key.split('.').pop();
  const n = name.toLowerCase();
  if (/(^|[_-])(ms|millis|milliseconds)$/.test(n) || /[a-z]Ms$/.test(name)) return { unit: 'secs', scale: 1e-3 };
  if (/(^|[_-])(us|µs|micros|microseconds)$/.test(n)) return { unit: 'secs', scale: 1e-6 };
  if (/(^|[_-])(ns|nanos|nanoseconds)$/.test(n)) return { unit: 'secs', scale: 1e-9 };
  if (/(^|[_-])(s|sec|secs|seconds)$/.test(n) || /^(upstream_)?(request|response|connect|header)_time$/.test(n)) return { unit: 'secs', scale: 1 };
  if (/(^|[_-])(bytes|size)$/.test(n) || n === 'bytes') return { unit: 'bytes', scale: 1 };
  return { unit: 'num', scale: 1 };
}

// isMeasure tells a number worth averaging, such as duration_ms, from a
// number that names something, such as status_code or user_id.
function isMeasure(key, value) {
  return /^-?\d+(\.\d+)?$/.test(value) && !/(^|[._-])(id|ids|status|code|port|pid|year|version|zip)$|[a-z]Id$/i.test(key);
}

function chartLabel(fn, field, by) {
  const what = fn === 'count' ? (field ? `Lines with ${field}` : 'Lines') : `${FN_LABEL[fn]} of ${field}`;
  return by ? `${what} by ${by}` : what;
}

function logsView(params, main, toolbar) {
  document.title = 'Logs · Logging Camp';
  const state = {
    q: params.get('q') || '',
    host: params.get('host') || '',
    source: params.get('source') || '',
    levels: new Set((params.get('level') || '').split(',').filter((l) => LEVELS.some((x) => x.key === l))),
    from: Number(params.get('from')) || null,
    to: Number(params.get('to')) || null,
    view: params.get('view') === 'patterns' ? 'patterns' : 'lines',
    chart: parseChart(params.get('chart')), // a field to chart from the lines, or null
    by: params.get('by') || '',
  };
  let lines = [];      // shown, newest first
  let next = null;     // cursor for older lines
  let head = 0;        // newest id the server had, for live updates
  let gen = 0;         // bumps on each full reload, so stale responses are dropped
  let stale = true;    // filters changed: reload everything
  let tailing = false;
  let facets = null, facetsAt = 0, total = null;
  const open = new Set(); // expanded line ids
  let held = [];       // new lines waiting while someone reads the list, newest first
  let pointerIn = false;
  let hoverHolds = true; // off after "new lines" is clicked, until the pointer leaves the list
  let metricHosts = new Set(); // hosts with metrics, to link to
  api('/api/v1/hosts').then((r) => { metricHosts = new Set(r.map((x) => x.name)); drawZoom(); }).catch(() => {});
  let saved = [];      // saved searches, shared by everyone
  let slackOn = false;
  let loadedSaved = null; // the saved search last opened, to offer updating it
  let patterns = null; // the last patterns response
  let newOnly = false; // show only patterns that are new in this range
  const templates = new Map(); // pattern id -> template, for the search note

  const searchIn = h('input', {
    class: 'search', type: 'search', value: state.q, spellcheck: 'false', 'aria-label': 'Search logs',
    placeholder: 'Search: timeout status:>=500 -path:/health*', autocomplete: 'off',
    role: 'combobox', 'aria-autocomplete': 'list', 'aria-expanded': 'false', 'aria-controls': 'log-suggest',
  });
  const suggestBox = h('div', { class: 'suggest', role: 'listbox', id: 'log-suggest', 'aria-label': 'Suggestions', hidden: true });
  const hostList = h('datalist', { id: 'log-hosts' });
  const sourceList = h('datalist', { id: 'log-sources' });
  const hostIn = h('input', { list: 'log-hosts', value: state.host, placeholder: 'all, or web-*', 'aria-label': 'Host', style: 'width:130px', spellcheck: 'false' });
  const sourceIn = h('input', { list: 'log-sources', value: state.source, placeholder: 'all, or *nginx*', 'aria-label': 'Source', style: 'width:150px', spellcheck: 'false' });
  const levelGroup = h('div', { class: 'segmented levels', role: 'group', 'aria-label': 'Levels' },
    LEVELS.map((lv) => h('button', {
      type: 'button', 'aria-pressed': String(state.levels.has(lv.key)),
      title: 'Show only these levels; none selected shows all',
      onclick: (e) => {
        if (state.levels.has(lv.key)) state.levels.delete(lv.key); else state.levels.add(lv.key);
        e.currentTarget.setAttribute('aria-pressed', String(state.levels.has(lv.key)));
        apply();
      },
    }, lv.icon ? h('span', { class: 'status ' + (lv.key === 'error' ? 'firing' : 'pending') }, icon(lv.icon)) : null, lv.label)));

  let typing = null;
  searchIn.addEventListener('input', () => {
    clearTimeout(typing);
    // Wait for a value before searching on a half-typed status:
    if (!/:$/.test(caretToken().text)) typing = setTimeout(apply, 350);
    suggest();
  });
  searchIn.addEventListener('keydown', (e) => {
    const open = !suggestBox.hidden && sugg.length > 0;
    if (open && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
      e.preventDefault();
      const opts = sugg.filter((x) => !x.header).length;
      if (e.key === 'ArrowDown') active = (active + 1) % opts;
      else active = active <= 0 ? opts - 1 : active - 1;
      drawSuggest();
    } else if (open && e.key === 'Tab' && !e.shiftKey) {
      e.preventDefault();
      pick(Math.max(active, 0));
    } else if (e.key === 'Enter') {
      if (open && active >= 0) { e.preventDefault(); pick(active); return; }
      clearTimeout(typing);
      closeSuggest();
      apply();
      remember();
    } else if (e.key === 'Escape' && open) {
      e.preventDefault();
      closeSuggest();
    }
  });
  searchIn.addEventListener('focus', () => suggest());
  searchIn.addEventListener('click', () => suggest());
  searchIn.addEventListener('blur', () => { closeSuggest(); remember(); });
  hostIn.addEventListener('change', apply);
  sourceIn.addEventListener('change', apply);

  // The toolbar stays pinned under the header. On a phone, host, source
  // and levels fold behind a Filters button so the pinned bar stays small.
  const help = h('div', { class: 'search-help', hidden: true });
  const searchErr = h('div', { class: 'search-error', role: 'alert', hidden: true });
  const patNote = h('div', { class: 'pattern-note', hidden: true });
  const savePanel = h('div', { class: 'save-panel', hidden: true });
  const saveBtn = h('button', {
    class: 'icon-btn save-toggle', type: 'button', 'aria-expanded': 'false',
    onclick: () => { savePanel.hidden = !savePanel.hidden; saveBtn.setAttribute('aria-expanded', String(!savePanel.hidden)); drawSavePanel(); },
  });
  const helpBtn = h('button', {
    class: 'btn help-toggle', type: 'button', 'aria-expanded': 'false', 'aria-label': 'Search help', title: 'Search help',
    onclick: () => { help.hidden = !help.hidden; helpBtn.setAttribute('aria-expanded', String(!help.hidden)); drawHelp(); },
  }, '?');
  const filtersBtn = h('button', {
    class: 'btn filters-toggle', type: 'button', 'aria-expanded': 'false',
    onclick: () => { const on = toolbar.classList.toggle('filters-open'); filtersBtn.setAttribute('aria-expanded', String(on)); },
  });
  toolbar.classList.add('pinned');
  toolbar.append(
    rangePicker(() => { state.from = state.to = null; apply(); }),
    h('div', { class: 'field grow search-wrap' }, searchIn, suggestBox),
    saveBtn, helpBtn, filtersBtn,
    h('div', { class: 'more-filters' },
      h('label', { class: 'field' }, 'Host', hostIn, hostList),
      h('label', { class: 'field' }, 'Source', sourceIn, sourceList),
      levelGroup),
    searchErr, patNote, savePanel, help);
  drawFiltersBtn();

  // Remember how tall the pinned bars are, so the new-lines button can sit
  // just below them.
  const pinSize = new ResizeObserver(() => {
    document.documentElement.style.setProperty('--pin-h', toolbar.getBoundingClientRect().bottom + 'px');
  });
  pinSize.observe(toolbar);
  const onScroll = () => {
    toolbar.classList.toggle('stuck', window.scrollY > 0);
    if (window.scrollY <= 40) maybeFlush();
  };
  window.addEventListener('scroll', onScroll, { passive: true });

  const volSub = h('div', { class: 'sub' });
  const volLegend = h('div', { class: 'vol-legend' });
  // Pins keep the search and filters, but not a zoomed-in time.
  const pinWhere = () => (state.q ? ' · ' + state.q : '') + (state.host ? ' on ' + state.host : '');
  const pinFilters = () => ({ q: state.q, host: state.host, source: state.source, level: [...state.levels].join(',') });
  const volPin = pinButton(() => ({ kind: 'logs', title: 'Log volume' + pinWhere(), params: pinFilters() }));
  const statPin = pinButton(() => state.chart && {
    kind: 'logstat', title: chartLabel(state.chart.fn, state.chart.field, state.by) + pinWhere(),
    params: { ...pinFilters(), chart: state.chart.field ? `${state.chart.fn}:${state.chart.field}` : state.chart.fn, by: state.by },
  });
  const volCard = h('section', { class: 'card panel wide' },
    h('div', { class: 'head' }, h('div', null, h('h3', null, 'Log volume'), volSub), h('div', { class: 'head-actions' }, volLegend, volPin)));
  const chart = new VolumeChart(volCard, (from, to) => { state.from = from; state.to = to; apply(); });

  // A chart of a field, such as p95 of duration_ms by route, once one is
  // picked from a line's fields.
  const statTitle = h('h3');
  const statSub = h('div', { class: 'sub' });
  const fnSel = h('select', { 'aria-label': 'What to chart' });
  const byIn = h('input', { list: 'by-fields', placeholder: 'Split by a field', 'aria-label': 'Split by', spellcheck: 'false' });
  const byList = h('datalist', { id: 'by-fields' });
  const statCard = h('section', { class: 'card panel wide statcard', hidden: true },
    h('div', { class: 'head' }, h('div', null, statTitle, statSub),
      h('div', { class: 'stat-controls field' }, fnSel, byIn, byList, statPin,
        h('button', { class: 'btn', type: 'button', title: 'Remove this chart', onclick: () => setChart(null) }, 'Remove'))));
  let statChart = null;
  let events = []; // markers for the charts
  fnSel.addEventListener('change', () => { state.chart.fn = fnSel.value; apply(); });
  byIn.addEventListener('change', () => { state.by = byIn.value.trim(); apply(); });
  const zoomBar = h('div', { class: 'zoom', hidden: true });
  const listHead = h('div', { class: 'loghead' });
  const list = h('div', { class: 'loglist', role: 'list' });
  const more = h('div', { class: 'logmore' });
  const patBox = h('div', { class: 'patlist', role: 'list' });
  const viewToggle = h('div', { class: 'segmented view-toggle', role: 'group', 'aria-label': 'Show' },
    [['lines', 'Lines'], ['patterns', 'Patterns']].map(([v, label]) => h('button', {
      type: 'button', 'aria-pressed': String(state.view === v), 'data-view': v,
      title: v === 'patterns' ? 'Group similar lines together' : 'Every line, newest first',
      onclick: () => setView(v),
    }, label)));
  const newBtn = h('button', {
    class: 'newlines', type: 'button', hidden: true,
    onclick: () => resume(),
  });
  main.append(volCard, zoomBar, statCard, h('section', { class: 'card logs' }, listHead, h('div', { class: 'newlines-wrap' }, newBtn), list, more, patBox));
  loadSaved();
  patBox.addEventListener('pointerenter', (e) => { if (e.pointerType === 'mouse') pointerIn = true; });
  patBox.addEventListener('pointerleave', () => { pointerIn = false; });
  showView();
  // A mouse over the list means someone is reading it. Touch doesn't
  // count; scrolling down does (see reading).
  list.addEventListener('pointerenter', (e) => { if (e.pointerType === 'mouse') pointerIn = true; });
  list.addEventListener('pointerleave', () => { pointerIn = false; hoverHolds = true; maybeFlush(); });

  function apply() {
    Object.assign(state, { q: searchIn.value.trim(), host: hostIn.value.trim(), source: sourceIn.value.trim() });
    drawFiltersBtn();
    const c = state.chart;
    const qs = q({
      q: state.q, host: state.host, source: state.source, level: [...state.levels].join(','), from: state.from, to: state.to,
      view: state.view === 'patterns' ? 'patterns' : null,
      chart: c ? (c.field ? `${c.fn}:${c.field}` : c.fn) : null, by: c && state.by ? state.by : null,
    });
    history.replaceState(null, '', '#/logs' + (qs ? '?' + qs : ''));
    drawPatternNote();
    drawSaveBtn();
    stale = true;
    refresh();
  }

  // ---- Suggestions: field names as you type, then their values ----
  let sugg = [];   // items: { label, hint, take } or { header }
  let active = -1; // index among the items that aren't headers
  let suggestSeq = 0;
  const valueCache = new Map(); // url -> { at, values }

  // caretToken is the word the caret is in, and where it starts and ends.
  function caretToken() {
    const v = searchIn.value, pos = searchIn.selectionStart ?? v.length;
    let a = pos, b = pos;
    while (a > 0 && !/\s/.test(v[a - 1])) a--;
    while (b < v.length && !/\s/.test(v[b])) b++;
    return { a, b, text: v.slice(a, b) };
  }

  // replaceToken puts text where the caret's word was.
  function replaceToken(tok, text) {
    const v = searchIn.value;
    const after = v.slice(tok.b);
    searchIn.value = v.slice(0, tok.a) + text + (text.endsWith(':') || after.startsWith(' ') ? '' : ' ') + after.trimStart();
    const pos = tok.a + text.length + (text.endsWith(':') ? 0 : 1);
    searchIn.setSelectionRange(pos, pos);
  }

  function keyNames() {
    const seen = new Set();
    const out = [];
    const add = (k, hint) => { if (!seen.has(k)) { seen.add(k); out.push([k, hint]); } };
    for (const k of ['level', 'host', 'source']) add(k, '');
    for (const k of facets?.tags || []) add(k, 'tag');
    for (const k of facets?.fields || []) add(k, 'field');
    return out;
  }

  // rank keeps matches that start with what was typed first, then ones
  // that contain it.
  function rank(items, typed, text) {
    const t = typed.toLowerCase();
    const starts = [], has = [];
    for (const it of items) {
      const v = text(it).toLowerCase();
      if (v.startsWith(t)) starts.push(it); else if (v.includes(t)) has.push(it);
    }
    return starts.concat(has);
  }

  async function suggest() {
    if (document.activeElement !== searchIn) return;
    const my = ++suggestSeq;
    const tok = caretToken();
    const neg = tok.text.startsWith('-') ? '-' : '';
    const t = tok.text.slice(neg.length);
    const m = t.match(/^([A-Za-z_@][\w.@/-]*):(.*)$/);
    if (!m) {
      if (!t) return showSuggest(emptySuggestions());
      const keys = rank(keyNames(), t, (k) => k[0]).filter(([k]) => k !== t).slice(0, 8);
      return showSuggest(keys.map(([k, hint]) => ({ label: neg + k + ':', hint, take: () => { replaceToken(tok, neg + k + ':'); suggest(); } })));
    }
    const [, key, typed] = m;
    if (/^[<>"*]|\.\./.test(typed) || key === 'pattern') return closeSuggest();
    let values;
    if (key === 'level') values = ['error', 'warn', 'info', 'debug', 'other'].map((v) => ({ value: v }));
    else if (key === 'host') values = (facets?.hosts || []).map((v) => ({ value: v }));
    else if (key === 'source') values = (facets?.sources || []).map((v) => ({ value: v }));
    else {
      // Values among lines matching the rest of the search, so they fit.
      const rest = (searchIn.value.slice(0, tok.a) + ' ' + searchIn.value.slice(tok.b)).trim();
      const url = '/api/v1/logs/values?' + q({ ...filters(), q: rest, key, limit: 30 });
      const hit = valueCache.get(url);
      if (hit && Date.now() - hit.at < 30000) values = hit.values;
      else {
        try { values = (await api(url)).values; } catch { values = []; }
        valueCache.set(url, { at: Date.now(), values });
        if (my !== suggestSeq) return;
      }
    }
    const items = rank(values, typed, (v) => v.value).filter((v) => v.value !== typed).slice(0, 10);
    showSuggest(items.map((v) => ({
      label: fieldTerm(key, v.value, neg === '-'), hint: v.count != null ? countFmt.format(v.count) : '',
      take: () => { replaceToken(tok, fieldTerm(key, v.value, neg === '-')); closeSuggest(); clearTimeout(typing); apply(); remember(); },
    })));
  }

  // With nothing typed, the box offers saved and recent searches.
  function emptySuggestions() {
    const out = [];
    if (saved.length) {
      out.push({ header: 'Saved searches' });
      for (const ss of saved) {
        out.push({
          label: h('span', null, ss.alert ? h('span', { class: 'sg-bell', title: 'Alerts on this search' }, icon('bell')) : null, h('span', { class: 'sg-name' }, ss.name)),
          hint: savedSummary(ss), take: () => { closeSuggest(); openSaved(ss); },
        });
      }
    }
    const recent = recentSearches().filter((r) => r !== state.q);
    if (recent.length) {
      out.push({ header: 'Recent' });
      for (const r of recent) {
        out.push({
          label: r, take: () => { searchIn.value = r; closeSuggest(); apply(); remember(); },
          remove: () => { store('recentSearches', recentSearches().filter((x) => x !== r)); suggest(); },
        });
      }
    }
    return out;
  }

  function showSuggest(items) {
    sugg = items;
    active = -1;
    drawSuggest();
  }

  function drawSuggest() {
    const open = sugg.length > 0 && document.activeElement === searchIn;
    suggestBox.hidden = !open;
    searchIn.setAttribute('aria-expanded', String(open));
    if (!open) { searchIn.removeAttribute('aria-activedescendant'); return; }
    let i = -1;
    fill(suggestBox, sugg.map((it) => {
      if (it.header) return h('div', { class: 'sg-head', role: 'presentation' }, it.header);
      const n = ++i;
      return h('div', {
        class: 'sg-opt', role: 'option', id: 'sg-' + n, 'aria-selected': String(n === active),
        onmousedown: (e) => e.preventDefault(), // keep the focus in the box
        onclick: () => pick(n),
      }, h('span', { class: 'sg-label' }, it.label), it.hint ? h('span', { class: 'sg-hint' }, it.hint) : null,
        it.remove ? h('button', {
          class: 'sg-x', type: 'button', 'aria-label': 'Remove', title: 'Remove',
          onclick: (e) => { e.stopPropagation(); it.remove(); },
        }, '×') : null);
    }));
    if (active >= 0) {
      searchIn.setAttribute('aria-activedescendant', 'sg-' + active);
      suggestBox.querySelector('#sg-' + active)?.scrollIntoView({ block: 'nearest' });
    } else searchIn.removeAttribute('aria-activedescendant');
  }

  function pick(n) {
    const it = sugg.filter((x) => !x.header)[n];
    if (it) it.take();
  }

  function closeSuggest() {
    suggestSeq++;
    sugg = [];
    drawSuggest();
  }

  // ---- Saved and recent searches ----
  function recentSearches() {
    const r = store('recentSearches');
    return Array.isArray(r) ? r.filter((x) => typeof x === 'string').slice(0, 8) : [];
  }

  function remember() {
    const v = searchIn.value.trim();
    if (!v || /:$/.test(v)) return;
    store('recentSearches', [v, ...recentSearches().filter((x) => x !== v)].slice(0, 8));
  }

  const searchKey = (o) => [o.q || '', o.host || '', o.source || '', (o.level || '').split(',').filter(Boolean).sort().join(','), o.view || ''].join('\x00');
  const currentSearch = () => ({ q: state.q, host: state.host, source: state.source, level: [...state.levels].join(','), view: state.view === 'patterns' ? 'patterns' : '' });
  const matchSaved = () => saved.find((ss) => searchKey(ss) === searchKey(currentSearch()));

  function savedSummary(ss) {
    const parts = [ss.q, ss.host && 'host:' + ss.host, ss.source && 'source:' + ss.source, ss.level && 'level:' + ss.level, ss.view === 'patterns' && 'patterns'];
    return parts.filter(Boolean).join(' ') || 'all logs';
  }

  async function loadSaved() {
    try {
      const r = await api('/api/v1/searches');
      saved = r.searches;
      slackOn = r.slack;
    } catch { /* the star still works; the list comes next time */ }
    drawSaveBtn();
    drawPatternNote(); // it says when the saved search's pattern split
  }

  function openSaved(ss) {
    searchIn.value = ss.q || '';
    hostIn.value = ss.host || '';
    sourceIn.value = ss.source || '';
    state.levels = new Set((ss.level || '').split(',').filter(Boolean));
    levelGroup.querySelectorAll('button').forEach((b, i) => b.setAttribute('aria-pressed', String(state.levels.has(LEVELS[i].key))));
    loadedSaved = ss.id;
    setView(ss.view === 'patterns' ? 'patterns' : 'lines', false);
    apply();
  }

  function drawSaveBtn() {
    const m = matchSaved();
    fill(saveBtn, icon(m ? 'starred' : 'star'));
    saveBtn.classList.toggle('on', !!m);
    const label = m ? `Saved as “${m.name}”` : 'Save this search';
    saveBtn.setAttribute('aria-label', label);
    saveBtn.title = label;
    if (!savePanel.hidden) drawSavePanel();
  }

  function drawSavePanel() {
    if (savePanel.hidden) return;
    const m = matchSaved();
    const prev = !m && loadedSaved ? saved.find((ss) => ss.id === loadedSaved) : null;
    const cur = currentSearch();
    const alertOn = h('input', { type: 'checkbox', checked: !!m?.alert });
    const op = h('select', { 'aria-label': 'More or fewer' },
      h('option', { value: '>' }, 'more than'), h('option', { value: '<' }, 'fewer than'));
    op.value = m?.alert?.op || '>';
    const threshold = h('input', { type: 'number', min: '0', step: '1', value: String(m?.alert?.threshold ?? 10), 'aria-label': 'Number of lines', style: 'width:80px' });
    const windowSel = h('select', { 'aria-label': 'Time window' },
      [['1m', '1 minute'], ['5m', '5 minutes'], ['15m', '15 minutes'], ['1h', '1 hour'], ['24h', '24 hours']].map(([v, l]) => h('option', { value: v }, l)));
    windowSel.value = m?.alert?.window || '5m';
    const alertFields = h('span', { class: 'alert-fields' }, op, threshold, 'matching lines in', windowSel);
    const syncAlert = () => { alertFields.classList.toggle('off', !alertOn.checked); };
    alertOn.addEventListener('change', syncAlert);
    syncAlert();
    const name = h('input', { value: m?.name || defaultName(cur), 'aria-label': 'Name', maxlength: '100', style: 'flex:1; min-width:180px' });
    const err = h('div', { class: 'search-error', role: 'alert', hidden: true });
    const body = () => ({
      ...cur, name: name.value.trim(),
      alert: alertOn.checked ? { op: op.value, threshold: Number(threshold.value) || 0, window: windowSel.value } : null,
    });
    const send = async (method, path, okText) => {
      err.hidden = true;
      try {
        const r = await api(path, { method, headers: { 'Content-Type': 'application/json' }, body: method === 'DELETE' ? undefined : JSON.stringify(body()) });
        if (r?.id) loadedSaved = r.id;
        await loadSaved();
        flash(okText);
      } catch (e) {
        err.textContent = e.message;
        err.hidden = false;
      }
    };
    const status = h('span', { class: 'muted save-status', role: 'status' });
    const flash = (t) => { status.textContent = t; setTimeout(() => { status.textContent = ''; }, 2500); };
    const buttons = m
      ? [h('button', { class: 'btn primary', type: 'button', onclick: () => send('PUT', '/api/v1/searches/' + m.id, 'Saved') }, 'Save changes'),
        h('button', { class: 'btn danger', type: 'button', onclick: (e) => confirmClick(e, () => send('DELETE', '/api/v1/searches/' + m.id, 'Deleted')) }, 'Delete')]
      : [h('button', { class: 'btn primary', type: 'button', onclick: () => send('POST', '/api/v1/searches', 'Saved') }, 'Save'),
        prev ? h('button', { class: 'btn', type: 'button', title: `Replace “${prev.name}” with this search`, onclick: () => { name.value = prev.name; send('PUT', '/api/v1/searches/' + prev.id, 'Updated'); } }, `Update “${prev.name}”`) : null];
    fill(savePanel,
      h('div', { class: 'save-title' }, m ? `Saved as “${m.name}”` : 'Save this search', h('span', { class: 'muted' }, ' · ' + savedSummary(cur))),
      h('div', { class: 'save-row' }, h('label', { class: 'field' }, 'Name', name)),
      h('div', { class: 'save-row' }, h('label', { class: 'check' }, alertOn, icon('bell'), 'Alert when there are'), alertFields),
      h('p', { class: 'muted save-hint' }, slackOn
        ? 'Alerts go to Slack and the Alerts page. The count is checked every few seconds.'
        : 'Alerts show on the Alerts page. Set alerts.slack_webhook in the server config to get them in Slack too.'),
      err,
      h('div', { class: 'actions' }, buttons, h('button', {
        class: 'btn', type: 'button', onclick: () => { savePanel.hidden = true; saveBtn.setAttribute('aria-expanded', 'false'); },
      }, 'Close'), status));
  }

  function defaultName(cur) {
    if (cur.q) return cur.q.length > 60 ? cur.q.slice(0, 60) + '…' : cur.q;
    if (cur.host) return 'Logs from ' + cur.host;
    return cur.level ? cur.level.replace(/,/g, ' and ') + ' lines' : 'All logs';
  }

  function setView(v, reload = true) {
    state.view = v;
    viewToggle.querySelectorAll('button').forEach((b) => b.setAttribute('aria-pressed', String(b.dataset.view === v)));
    showView();
    if (reload) apply();
  }

  function showView() {
    const pats = state.view === 'patterns';
    list.hidden = more.hidden = pats;
    patBox.hidden = !pats;
    if (pats) newBtn.hidden = true;
  }

  // drawPatternNote spells out pattern: terms in the search, which are
  // otherwise just IDs, with a button to drop each. A term whose patterns
  // have had no lines for a day says so.
  async function drawPatternNote() {
    const asked = state.q;
    const terms = asked.split(/\s+/).map((t) => t.match(/^(-?)pattern:([0-9a-f]{8}(?:,[0-9a-f]{8})*)$/)).filter(Boolean);
    patNote.hidden = !terms.length;
    if (!terms.length) return;
    const ids = [...new Set(terms.flatMap((m) => m[2].split(',')))].slice(0, 100);
    const seen = new Map(); // pattern id -> its newest stored line, ms
    try {
      const r = await api('/api/v1/logs/patterns/' + ids.join(','));
      for (const p of r.patterns) { templates.set(p.id, p.template); seen.set(p.id, p.last); }
    } catch { /* the note just shows the IDs */ }
    if (state.q !== asked) return;
    fill(patNote, terms.map((m) => {
      const list = m[2].split(',');
      const tpls = list.slice(0, 3).map((id) => templates.has(id) ? templateEl(templates.get(id)) : h('span', { class: 'tpl' }, id));
      const last = Math.max(0, ...list.map((id) => seen.get(id) || 0));
      return h('span', { class: 'chip pattern-chip' },
        h('span', { class: 'muted' }, m[1] ? 'Hiding lines like ' : 'Only lines like '),
        tpls.flatMap((el, i) => (i ? [h('span', { class: 'muted' }, ' or '), el] : [el])),
        list.length > 3 ? h('span', { class: 'muted' }, ` or ${list.length - 3} more`) : null,
        !m[1] && last < Date.now() - 864e5 ? quietNote(last, true) : null,
        h('button', {
          class: 'x', type: 'button', 'aria-label': 'Remove this filter', title: 'Remove',
          onclick: () => { searchIn.value = searchIn.value.split(/\s+/).filter((t) => t !== m[0]).join(' '); apply(); },
        }, '×'));
    }), matchSaved()?.split ? splitNote(matchSaved().split) : null);
  }
  function clearAll() {
    searchIn.value = hostIn.value = sourceIn.value = '';
    state.levels.clear();
    levelGroup.querySelectorAll('button').forEach((b) => b.setAttribute('aria-pressed', 'false'));
    state.from = state.to = null;
    apply();
  }

  function filters() {
    const base = { q: state.q, host: state.host, source: state.source, level: [...state.levels].join(',') };
    return state.from ? { ...base, from: state.from, to: state.to } : { ...base, range: rangeSeconds() + 's' };
  }

  const hl = () => highlighter(searchTerms(state.q));

  function drawFiltersBtn() {
    const n = (state.host ? 1 : 0) + (state.source ? 1 : 0) + (state.levels.size ? 1 : 0);
    fill(filtersBtn, 'Filters', n ? h('span', { class: 'count' }, String(n)) : null);
  }

  // addTerm adds a filter to the search, replacing one that says the
  // opposite (status:500 after -status:500).
  function addTerm(term) {
    const opposite = term.startsWith('-') ? term.slice(1) : '-' + term;
    const terms = searchIn.value.trim().split(/\s+/).filter((t) => t && t !== opposite && t !== term);
    searchIn.value = [...terms, term].join(' ');
    apply();
  }

  const EXAMPLES = [
    ['timeout', 'lines with a word starting with “timeout”'],
    ['"connection refused"', 'this exact phrase'],
    ['-healthz', 'leave out lines with this word'],
    ['status:>=500', 'a field compared as a number; also >, <, <='],
    ['status:500,502', 'any of these values'],
    ['path:/api/*', 'a field matching a pattern; * matches anything'],
    ['duration_ms:100..500', 'a range, ends included'],
    ['user_id:*', 'lines that have this field'],
    ['-path:/health*', 'leave out lines where a field matches'],
    ['level:error,warn host:web-* source:*nginx*', 'level, host and source work here too'],
  ];
  function drawHelp() {
    if (help.hidden) return;
    const fields = [...(facets?.fields || []).slice(0, 40), ...(facets?.tags || [])];
    fill(help,
      h('div', { class: 'examples' }, EXAMPLES.map(([ex, what]) => h('div', null,
        h('button', { class: 'linkish', type: 'button', onclick: () => { searchIn.value = ex; apply(); } }, ex),
        h('span', { class: 'muted' }, what)))),
      fields.length ? h('div', { class: 'fieldlist' }, h('span', { class: 'muted' }, 'Fields in your logs: '),
        fields.map((f) => h('button', {
          class: 'chip', type: 'button',
          onclick: () => { searchIn.value = (searchIn.value.trim() + ' ' + f + ':').trimStart(); searchIn.focus(); },
        }, f))) : null);
  }

  // reading reports whether someone is looking at the list, in which case
  // new lines wait instead of pushing what they're reading down the page.
  function reading() {
    return open.size > 0 || (pointerIn && hoverHolds) || String(getSelection()) !== '' || window.scrollY > 40;
  }

  // resume goes back to live: it closes open lines, clears any selection and
  // shows what was held. A pointer resting on the list doesn't hold lines
  // again until it leaves the list and comes back.
  function resume() {
    for (const d of list.querySelectorAll('.logdetail')) {
      d.parentElement.querySelector('.logline').setAttribute('aria-expanded', 'false');
      d.remove();
    }
    open.clear();
    getSelection().removeAllRanges();
    hoverHolds = false;
    window.scrollTo({ top: 0 });
    flushHeld();
  }

  function maybeFlush() {
    if (held.length && !reading()) flushHeld();
  }

  function drawNewBtn() {
    newBtn.hidden = !held.length;
    newBtn.textContent = `↑ ${countFmt.format(held.length)} new line${held.length === 1 ? '' : 's'}`;
  }

  function flushHeld() {
    if (!held.length) return;
    if (held.length >= MAX_SHOWN) { held = []; drawNewBtn(); stale = true; refresh(); return; }
    const fresh = held;
    held = [];
    if (!lines.length) list.replaceChildren();
    lines = fresh.concat(lines);
    const re = hl();
    list.prepend(...fresh.map((l) => { const el = row(l, re); el.classList.add('fresh'); return el; }));
    if (lines.length > MAX_SHOWN) {
      lines.length = MAX_SHOWN;
      while (list.children.length > MAX_SHOWN) list.lastChild.remove();
      const last = lines[lines.length - 1];
      next = `${last.ts}:${last.id}`;
      drawMore();
    }
    drawNewBtn();
    drawHead();
  }

  function row(l, re) {
    const nl = l.message.indexOf('\n');
    const first = nl < 0 ? l.message : l.message.slice(0, nl);
    const extra = nl < 0 ? 0 : l.message.split('\n').length - 1;
    const el = h('div', { class: 'logrow lv-' + (l.level || 'other'), role: 'listitem' });
    const fields = inlineFields(l);
    const line = h('div', { class: 'logline', role: 'button', tabindex: '0', 'aria-expanded': 'false' },
      h('span', { class: 'lt' }, logTime(l.ts)),
      h('span', { class: 'll' }, l.level ? l.level.toUpperCase() : '–'),
      h('span', { class: 'lh' }, l.host),
      h('span', { class: 'ls', title: l.source }, shortSource(l.source)),
      h('span', { class: 'lm' }, marked(first, re),
        extra ? h('span', { class: 'extra' }, ` +${extra} line${extra > 1 ? 's' : ''}`) : null,
        // The space lets a narrow screen wrap between fields.
        fields.flatMap(([k, v]) => [' ', h('span', { class: 'kv' }, h('span', { class: 'k' }, k + '='), marked(v.length > 80 ? v.slice(0, 80) + '…' : v, re))])));
    // Selecting text to copy shouldn't also toggle the line.
    line.addEventListener('click', () => { if (!String(getSelection())) toggle(el, line, l); });
    line.addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggle(el, line, l); } });
    el.append(line);
    if (open.has(l.id)) toggle(el, line, l);
    return el;
  }

  function toggle(el, line, l) {
    const shown = el.querySelector('.logdetail');
    line.setAttribute('aria-expanded', String(!shown));
    if (shown) { shown.remove(); open.delete(l.id); maybeFlush(); return; }
    open.add(l.id);
    el.append(detail(l));
  }

  function detail(l) {
    const re = hl();
    const ctx = h('div', { class: 'ctx' });
    const kv = (k, v) => h('div', null, h('dt', null, k), h('dd', null, v));
    const narrow = (input, v) => () => { input.value = v; apply(); };
    const ctxBtn = h('button', {
      class: 'btn', type: 'button',
      onclick: async () => {
        ctxBtn.disabled = true;
        try {
          const r = await api('/api/v1/logs/context?' + q({ id: l.id, n: 15 }));
          fill(ctx, h('div', { class: 'ctx-title' }, `Around this line in ${l.host} · ${l.source}`),
            r.lines.map((c) => h('div', { class: 'ctxline lv-' + (c.level || 'other') + (c.id === l.id ? ' target' : '') },
              h('span', { class: 'lt' }, logTime(c.ts)), h('span', { class: 'lm' }, c.message))));
          // Center the line itself, with what came before and after around it.
          const target = ctx.querySelector('.target');
          if (target) ctx.scrollTop = target.offsetTop - (ctx.clientHeight - target.offsetHeight) / 2;
        } catch (err) {
          fill(ctx, h('p', { class: 'muted' }, err.message));
        } finally {
          ctxBtn.disabled = false;
        }
      },
    }, 'Show surrounding lines');
    const copyBtn = h('button', {
      class: 'btn', type: 'button',
      onclick: async () => {
        try { await navigator.clipboard.writeText(l.message); copyBtn.textContent = 'Copied'; } catch { copyBtn.textContent = 'Can’t copy here'; }
        setTimeout(() => { copyBtn.textContent = 'Copy message'; }, 1500);
      },
    }, 'Copy message');
    const jsonBtn = h('button', {
      class: 'btn', type: 'button',
      onclick: async () => {
        const doc = { time: new Date(l.ts).toISOString(), host: l.host, source: l.source, level: l.level || null, message: l.message, tags: l.tags || {}, fields: l.attrs || {} };
        try { await navigator.clipboard.writeText(JSON.stringify(doc, null, 2)); jsonBtn.textContent = 'Copied'; } catch { jsonBtn.textContent = 'Can’t copy here'; }
        setTimeout(() => { jsonBtn.textContent = 'Copy as JSON'; }, 1500);
      },
    }, 'Copy as JSON');
    // Each field can narrow the search to its value, or leave it out.
    const fieldRow = (k, v, valueEl) => {
      const acts = FIELD_KEY.test(k) ? h('span', { class: 'fact' },
        h('button', { class: 'mini', type: 'button', title: `Only lines where ${k} is this`, onclick: () => addTerm(fieldTerm(k, v)) }, 'Filter'),
        h('button', { class: 'mini', type: 'button', title: `Leave out lines where ${k} is this`, onclick: () => addTerm(fieldTerm(k, v, true)) }, 'Exclude'),
        chartBtn(k, v)) : null;
      return h('div', null, h('dt', null, k), h('dd', null, valueEl, acts));
    };
    const tags = Object.entries(l.tags || {});
    const attrs = Object.entries(l.attrs || {}).sort((a, b) => a[0].localeCompare(b[0]));
    return h('div', { class: 'logdetail' },
      l.message ? h('pre', { class: 'msg' }, marked(l.message, re)) : null,
      h('dl', { class: 'meta' },
        kv('Time', longFmt.format(new Date(l.ts)) + ` (${String(l.ts % 1000).padStart(3, '0')} ms)`),
        kv('Host', h('a', { href: '#/host/' + encodeURIComponent(l.host) }, l.host)),
        kv('Source', l.source),
        kv('Level', l.level || 'None detected'),
        l.pattern ? kv('Similar lines', h('span', { class: 'chips' },
          h('button', { class: 'mini', type: 'button', title: 'Only lines with the same shape as this one', onclick: () => addTerm('pattern:' + l.pattern) }, 'Only these'),
          h('button', { class: 'mini', type: 'button', title: 'Leave out lines with the same shape as this one', onclick: () => addTerm('-pattern:' + l.pattern) }, 'Hide these'),
          h('button', { class: 'mini', type: 'button', title: 'Group the search results by shape', onclick: () => setView('patterns') }, 'See all patterns'))) : null,
        tags.length ? kv('Tags', h('span', { class: 'chips' }, tags.map(([k, v]) => h('button', {
          class: 'chip', type: 'button', title: `Only lines tagged ${k}:${v}`, onclick: () => addTerm(fieldTerm(k, v)),
        }, `${k}:${v}`)))) : null),
      attrs.length ? h('div', { class: 'fields-title' }, 'Fields') : null,
      attrs.length ? h('dl', { class: 'meta fields' }, attrs.map(([k, v]) => fieldRow(k, v, h('span', { class: 'fv' }, marked(v, re))))) : null,
      h('div', { class: 'actions' }, ctxBtn,
        TRACE_ID.test(l.attrs?.trace_id || '') ? h('a', { class: 'btn', href: '#/trace/' + l.attrs.trace_id }, 'View trace') : null,
        metricHosts.has(l.host) ? h('a', { class: 'btn', href: `#/host/${encodeURIComponent(l.host)}?at=${Math.floor(l.ts / 1000)}` }, 'Host metrics at this time') : null,
        h('button', { class: 'btn', type: 'button', onclick: narrow(hostIn, l.host) }, 'Only this host'),
        h('button', { class: 'btn', type: 'button', onclick: narrow(sourceIn, l.source) }, 'Only this source'),
        copyBtn, jsonBtn),
      ctx);
  }

  // chartBtn charts a field over time: a measure such as duration_ms by its
  // p95 or average, anything else as a count of lines split by its value.
  function chartBtn(k, v) {
    if (isMeasure(k, v)) {
      const fn = fieldUnit(k).unit === 'secs' ? 'p95' : 'avg';
      return h('button', { class: 'mini', type: 'button', title: `Chart ${FN_LABEL[fn]} of ${k} over time`, onclick: () => setChart({ fn, field: k }, '') }, 'Chart');
    }
    // A value that's different on every line, such as a request ID, would
    // give a line per value.
    if (v.length > 80 || /^[[{]/.test(v) || /^(id|uuid|guid)$|(^|[._-])(trace|span|request|req|correlation|message|event)_?id$/i.test(k)) return null;
    return h('button', { class: 'mini', type: 'button', title: `Chart how many lines have each ${k} over time`, onclick: () => setChart({ fn: 'count', field: '' }, k) }, 'Count by');
  }

  function setChart(c, by = '') {
    state.chart = c;
    state.by = by;
    apply();
    if (c) window.scrollTo({ top: 0 });
  }

  function statsURL() {
    return '/api/v1/logs/stats?' + q({ ...filters(), fn: state.chart.fn, field: state.chart.field || null, by: state.by || null });
  }

  function drawStats(res) {
    statCard.hidden = !res;
    if (!res) return;
    const { fn, field } = state.chart;
    const u = field && fn !== 'count' ? fieldUnit(field) : { unit: 'num', scale: 1 };
    if (!statChart || statChart.unit !== u.unit) {
      statChart?.destroy();
      statCard.querySelectorAll('.chart, .legend, .note').forEach((el) => el.remove());
      statChart = new LineChart(statCard, {
        unit: u.unit,
        onPick: (t) => { state.from = t; state.to = t + (statChart.range?.step || 60); apply(); },
      });
      statChart.events = events;
    }
    const fns = field ? Object.keys(FN_LABEL) : ['count'];
    fill(fnSel, fns.map((f) => h('option', { value: f, selected: f === fn }, f === 'count' && field ? 'Count' : FN_LABEL[f])));
    fnSel.hidden = !field;
    if (document.activeElement !== byIn) byIn.value = state.by;
    fill(byList, ['host', 'source', 'level', ...(facets?.tags || []), ...(facets?.fields || []).slice(0, 60)].map((x) => h('option', { value: x })));
    statTitle.textContent = chartLabel(fn, field, state.by);
    const shown = res.series.length;
    statSub.textContent = !shown ? `No lines have a number in ${field || 'this field'} in this time range.`
      : `per ${fmtDuration(res.step)}` + (res.groups > shown ? ` · busiest ${shown} of ${countFmt.format(res.groups)} values` : '');
    statChart.setData(statSeries(res, fn, field, u), res);
  }

  function emptyState() {
    if (state.q || state.host || state.source || state.levels.size || state.from) {
      return h('div', { class: 'empty-state' }, h('h2', null, 'No lines match'),
        h('p', null, 'Try a longer time range, or loosen the search and filters.'),
        h('button', { class: 'btn', type: 'button', onclick: clearAll }, 'Clear filters'));
    }
    if (facets?.hosts.length) {
      return h('div', { class: 'empty-state' }, h('h2', null, 'Nothing in this time range'),
        h('p', null, `Logs have arrived this week, just not in the last ${app.range}.`));
    }
    return h('div', { class: 'empty-state' }, h('h2', null, 'No logs yet'),
      h('p', null, 'The agent ships the systemd journal and Kubernetes pod logs on its own. Add log files with --logs:'),
      h('pre', null, `loggingcamp agent --logs '/var/log/nginx/*.log,/var/www/*/storage/logs/*.log'`),
      h('p', null, 'Apps can also send logs straight here with OpenTelemetry:'),
      h('pre', null, `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=${location.origin}/v1/logs\nOTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/protobuf\nOTEL_EXPORTER_OTLP_LOGS_HEADERS="Authorization=Bearer%20<your API key>"`));
  }

  function drawHead() {
    const live = !state.from && !app.paused;
    const holding = live && held.length > 0 && state.view === 'lines';
    const order = state.view === 'patterns' ? 'most common first' : 'newest first';
    let count = null;
    if (state.view === 'patterns' && patterns) {
      const fresh = patterns.patterns.filter((p) => p.new).length;
      count = h('span', { class: 'muted pat-count' },
        `${countFmt.format(patterns.groups)} pattern${patterns.groups === 1 ? '' : 's'} in ${countFmt.format(patterns.lines)} lines`,
        patterns.groups > patterns.patterns.length ? `, top ${patterns.patterns.length} shown` : '',
        fresh ? h('button', {
          class: 'mini new-toggle', type: 'button', 'aria-pressed': String(newOnly),
          title: 'Patterns that first appeared in this time range',
          onclick: () => { newOnly = !newOnly; drawPatterns(); drawHead(); },
        }, newOnly ? `Showing ${fresh} new · show all` : `${fresh} new`) : null);
    } else if (state.view === 'lines' && total != null) {
      count = h('span', { class: 'muted' }, `Showing ${countFmt.format(lines.length)} of ${countFmt.format(Math.max(total, lines.length))} lines`);
    }
    fill(listHead,
      h('span', { class: 'head-left' }, viewToggle,
        h('span', { class: 'livetag' + (live && !holding ? ' on' : '') }, h('span', { class: 'pulse', 'aria-hidden': 'true' }),
          (holding ? 'Paused while you read, ' : live ? 'Live, ' : state.from ? 'Fixed time range, ' : 'Paused, ') + order)),
      count);
  }

  function drawPatterns() {
    if (!patterns) return;
    for (const p of patterns.patterns) templates.set(p.id, p.template);
    if (!patterns.patterns.length) { patBox.replaceChildren(emptyState()); return; }
    const shown = patterns.patterns.filter((p) => !newOnly || p.new);
    const top = Math.max(1, ...shown.map((p) => p.count));
    patBox.replaceChildren(...shown.map((p) => {
      const only = () => { setView('lines', false); addTerm('pattern:' + p.id); };
      const share = p.count / Math.max(1, patterns.lines);
      return h('div', { class: 'patrow lv-' + (p.level || 'other'), role: 'listitem' },
        h('div', {
          class: 'patline', role: 'button', tabindex: '0', title: 'Show these lines',
          onclick: (e) => { if (!e.target.closest('button') && !String(getSelection())) only(); },
          onkeydown: (e) => { if (e.key === 'Enter') { e.preventDefault(); only(); } },
        },
          h('span', { class: 'pc' }, h('b', null, countFmt.format(p.count)),
            h('span', { class: 'share', title: 'Share of matching lines' }, share >= 0.001 ? (share * 100).toFixed(share >= 0.1 ? 0 : 1) + '%' : '<0.1%'),
            h('span', { class: 'bar' }, h('i', { style: `width:${Math.max(2, (p.count / top) * 100).toFixed(1)}%` }))),
          h('span', { class: 'pt' },
            h('span', { class: 'ptop' }, p.new ? h('span', { class: 'badge-new', title: `First seen ${logTime(p.first_seen)}` }, 'New') : null,
              p.level ? h('span', { class: 'll' }, p.level.toUpperCase()) : null,
              p.level !== 'error' && p.errors ? h('span', { class: 'perr' }, `${countFmt.format(p.errors)} error${p.errors === 1 ? '' : 's'}`) : null,
              templateEl(p.template)),
            // A pattern with nothing that varies is its own example.
            /<(num|id|ip|time|email|\*)>/.test(p.template) ? h('span', { class: 'psample', title: p.sample }, p.sample) : null),
          h('span', { class: 'ptrend', title: `Last seen ${ago(p.last / 1000)}` }, trendBars(p.trend, p.level), h('span', { class: 'plast' }, ago(p.last / 1000))),
          h('span', { class: 'pa' },
            h('button', { class: 'mini', type: 'button', title: 'Leave these lines out of the search', onclick: () => addTerm('-pattern:' + p.id) }, 'Hide'))));
    }));
  }

  function drawMore() {
    fill(more, next
      ? h('button', { class: 'btn', type: 'button', onclick: loadOlder }, 'Load older lines')
      : lines.length ? h('span', { class: 'muted' }, 'That’s everything in this time range.') : null);
  }

  function drawList() {
    const re = hl();
    list.classList.toggle('dated', lines.some((l) => !sameDay(new Date(l.ts), new Date())));
    if (!lines.length) list.replaceChildren(emptyState());
    else list.replaceChildren(...lines.map((l) => row(l, re)));
    drawMore();
    drawHead();
  }

  function drawVolume(hist) {
    chart.setData(hist);
    loadEvents(hist.from, hist.to, exactHost(state.host)).then((evts) => {
      events = evts;
      chart.setEvents(evts);
      statChart?.setEvents(evts);
    });
    const totals = chart.totals();
    total = totals.reduce((a, b) => a + b, 0);
    volSub.textContent = `${countFmt.format(total)} lines, counted per ${fmtDuration(hist.step)}`;
    fill(volLegend, VOLUME.map((g, i) => h('span', null, h('i', { class: 'key sq', style: `background:${g.color}` }), `${g.label} ${countFmt.format(totals[i])}`)));
    drawHead();
  }

  function drawZoom() {
    zoomBar.hidden = !state.from;
    if (!state.from) return;
    fill(zoomBar,
      h('span', null, `Zoomed in to ${dayFmt.format(new Date(state.from * 1000))} ${clockFmt.format(new Date(state.from * 1000))} – ${clockFmt.format(new Date(state.to * 1000))}`),
      metricHosts.has(state.host) ? h('a', { class: 'btn', href: `#/host/${encodeURIComponent(state.host)}?` + q({ from: state.from - 900, to: state.to + 900 }) }, `${state.host} metrics at this time`) : null,
      h('button', { class: 'btn', type: 'button', onclick: () => { state.from = state.to = null; apply(); } }, `Back to the last ${app.range}`));
  }

  async function full() {
    const my = ++gen;
    const f = filters();
    const wantFacets = !facets || Date.now() - facetsAt > 60000;
    let res, hist, fc, stats;
    const pats = state.view === 'patterns';
    try {
      [res, hist, fc, stats] = await Promise.all([
        api(pats ? '/api/v1/logs/patterns?' + q({ ...f, limit: 100 }) : '/api/v1/logs?' + q({ ...f, limit: 200 })),
        api('/api/v1/logs/histogram?' + q(f)),
        wantFacets ? api('/api/v1/logs/facets?range=168h') : null,
        state.chart ? api(statsURL()) : null,
      ]);
    } catch (err) {
      // A search the server can't read: say why next to the box, and keep
      // showing the last results.
      if (err.status !== 400 || my !== gen) throw err;
      searchErr.textContent = err.message;
      searchErr.hidden = false;
      stale = false;
      const box = pats ? patBox : list;
      if (!box.childElementCount) {
        // Nothing shown yet, so there are no last results to keep.
        box.replaceChildren(h('div', { class: 'empty-state' }, h('h2', null, 'Check the search'),
          h('p', null, err.message + '.'),
          h('button', { class: 'btn', type: 'button', onclick: clearAll }, 'Clear filters')));
      }
      return;
    }
    if (my !== gen) return;
    searchErr.hidden = true;
    held = [];
    drawNewBtn();
    if (fc) {
      facets = fc;
      facetsAt = Date.now();
      fill(hostList, fc.hosts.map((x) => h('option', { value: x })));
      fill(sourceList, fc.sources.map((x) => h('option', { value: x })));
      drawHelp();
    }
    stale = false;
    drawZoom();
    drawStats(stats);
    if (pats) {
      patterns = res;
      lines = [];
      head = 0;
      drawVolume(hist);
      drawPatterns();
      drawPatternNote();
      return;
    }
    lines = res.lines;
    next = res.next;
    head = res.head;
    drawVolume(hist);
    drawList();
  }

  // refreshPatterns updates the counts, unless someone is looking at the
  // rows, which would jump as the order changes.
  async function refreshPatterns() {
    if (pointerIn) return;
    const my = gen;
    const res = await api('/api/v1/logs/patterns?' + q({ ...filters(), limit: 100 }));
    if (my !== gen || pointerIn) return;
    patterns = res;
    drawPatterns();
    drawHead();
  }

  async function loadOlder(e) {
    e.currentTarget.disabled = true;
    const my = gen;
    try {
      const res = await api('/api/v1/logs?' + q({ ...filters(), limit: 200, before: next }));
      if (my !== gen) return;
      lines.push(...res.lines);
      next = res.next;
      const re = hl();
      list.append(...res.lines.map((l) => row(l, re)));
      list.classList.toggle('dated', lines.some((l) => !sameDay(new Date(l.ts), new Date())));
      drawMore();
      drawHead();
    } catch (err) {
      banner(main, err);
      drawMore();
    }
  }

  // tail fetches lines that arrived since the last look and puts them on top.
  async function tail() {
    if (stale || state.from || tailing || state.view === 'patterns') return;
    if (!head) { stale = true; return full(); }
    tailing = true;
    const my = gen;
    try {
      const res = await api('/api/v1/logs?' + q({ ...filters(), after: head, limit: 500 }));
      if (my !== gen) return;
      head = res.head;
      const seen = new Set([...held, ...lines.slice(0, 500)].map((l) => l.id));
      const fresh = res.lines.filter((l) => !seen.has(l.id));
      if (!fresh.length) return;
      if (total != null) total += fresh.length;
      held = fresh.concat(held);
      if (reading()) { drawNewBtn(); drawHead(); } else flushHeld();
    } finally {
      tailing = false;
    }
  }

  const ticker = setInterval(() => { if (!app.paused && !document.hidden) tail().catch(() => {}); }, 2000);

  return {
    nav: 'logs',
    destroy() {
      chart.destroy(); statChart?.destroy(); clearInterval(ticker); clearTimeout(typing);
      pinSize.disconnect();
      window.removeEventListener('scroll', onScroll);
      document.documentElement.style.removeProperty('--pin-h');
    },
    async refresh() {
      if (stale) return full();
      if (state.from) return; // a fixed window doesn't change
      const my = gen;
      const [hist, stats] = await Promise.all([api('/api/v1/logs/histogram?' + q(filters())), state.chart ? api(statsURL()) : null]);
      if (my !== gen) return;
      drawVolume(hist);
      drawStats(stats);
      if (state.view === 'patterns') return refreshPatterns();
      await tail();
    },
  };
}

// ---------- boot ----------

// ---------- traces ----------

const TRACE_EXAMPLES = [
  ['status:error', 'Requests that failed'],
  ['duration:>500ms', 'Slower than half a second'],
  ['service:checkout', 'One service’s requests'],
  ['http.route:/api/*', 'Routes that match; * matches anything'],
  ['http.response.status_code:>=500', 'Attributes compare as numbers too'],
  ['-name:"GET /health"', 'Leave out health checks'],
  ['timeout', 'Text in the name, the error or any attribute'],
];

const TRACE_ID = /^[0-9a-f]{32}$/;
const SVC_COLORS = 7; // --s1 to --s7; --s8 is too close to the error red
let tracesHash = '#/traces'; // the request list last shown, to go back to

function fmtUs(us) { return fmtSeconds(us / 1e6); }

// fmtRate shows a request rate in the unit that keeps it readable.
function fmtRate(perSec) {
  if (perSec >= 1 || perSec === 0) return compact(perSec) + '/s';
  if (perSec * 60 >= 1) return trim(perSec * 60, 1) + '/min';
  return trim(perSec * 3600, 1) + '/h';
}

function httpStatus(attrs) {
  return attrs?.['http.response.status_code'] || attrs?.['http.status_code'] || '';
}

function tracesView(params, main, toolbar) {
  document.title = 'Traces · Logging Camp';
  const state = { q: params.get('q') || '', sort: params.get('sort') === 'slowest' ? 'slowest' : 'newest' };
  const openSvc = new Set();
  let gen = 0;
  let last = null;

  const searchIn = h('input', {
    class: 'search', type: 'search', value: state.q, spellcheck: 'false', autocomplete: 'off', 'aria-label': 'Search requests',
    placeholder: 'Search: status:error duration:>500ms http.route:/api/*',
  });
  const searchErr = h('div', { class: 'search-error', role: 'alert', hidden: true });
  const help = h('div', { class: 'search-help', hidden: true },
    h('div', { class: 'examples' }, TRACE_EXAMPLES.map(([ex, what]) => h('div', null,
      h('button', { class: 'linkish', type: 'button', onclick: () => { searchIn.value = ex; apply(); } }, ex),
      h('span', { class: 'muted' }, what)))));
  const helpBtn = h('button', {
    class: 'btn help-toggle', type: 'button', 'aria-expanded': 'false', 'aria-label': 'Search help', title: 'Search help',
    onclick: () => { help.hidden = !help.hidden; helpBtn.setAttribute('aria-expanded', String(!help.hidden)); },
  }, '?');
  let typing = null;
  searchIn.addEventListener('input', () => {
    clearTimeout(typing);
    if (!/:$/.test(searchIn.value)) typing = setTimeout(apply, 400);
  });
  searchIn.addEventListener('keydown', (e) => { if (e.key === 'Enter') { clearTimeout(typing); apply(); } });
  toolbar.classList.add('pinned');
  toolbar.append(rangePicker(apply), h('div', { class: 'field grow' }, searchIn), helpBtn, searchErr, help);

  const sortGroup = h('div', { class: 'segmented view-toggle', role: 'group', 'aria-label': 'Sort' },
    [['newest', 'Newest'], ['slowest', 'Slowest']].map(([v, label]) => h('button', {
      type: 'button', 'aria-pressed': String(state.sort === v),
      onclick: (e) => {
        state.sort = v;
        sortGroup.querySelectorAll('button').forEach((b) => b.setAttribute('aria-pressed', String(b === e.currentTarget)));
        apply();
      },
    }, label)));
  const svcSub = h('div', { class: 'sub' });
  const svcBody = h('div', { class: 'table-wrap' });
  const listSub = h('div', { class: 'sub' });
  const listBody = h('div', { class: 'tracelist', role: 'list' });
  const svcCard = h('section', { class: 'card svc-card' },
    h('div', { class: 'card-head' }, h('div', null, h('h3', null, 'Services'), svcSub)), svcBody);
  const listCard = h('section', { class: 'card' },
    h('div', { class: 'card-head' }, h('div', null, h('h3', null, 'Requests'), listSub), sortGroup), listBody);
  main.append(svcCard, listCard);

  function apply() {
    state.q = searchIn.value.trim();
    history.replaceState(null, '', '#/traces?' + q({ q: state.q, sort: state.sort === 'slowest' ? 'slowest' : null }));
    tracesHash = location.hash;
    refresh();
  }

  function addTerm(term) {
    const terms = searchIn.value.trim();
    if (!terms.split(/\s+/).includes(term)) searchIn.value = (terms + ' ' + term).trim();
    apply();
    window.scrollTo({ top: 0 });
  }

  function errCell(errors, requests) {
    if (!errors) return h('span', { class: 'muted' }, 'None');
    const pct = (errors / requests) * 100;
    const label = (pct < 1 ? trim(pct, 1) : trim(pct, 0)) + '%';
    return h('span', { class: 'num' }, status(pct >= 5 ? 'firing' : 'pending', label), h('span', { class: 'muted' }, ` ${countFmt.format(errors)}`));
  }

  function drawServices(res) {
    const secs = Math.max(1, (res.to - res.from) / 1000);
    const svcs = res.services;
    svcSub.textContent = svcs.length ? 'Requests each service handled, with how many failed and how long they took' : '';
    if (!svcs.length) { svcCard.hidden = true; return; }
    svcCard.hidden = false;
    const rows = [];
    for (const st of svcs) {
      const isOpen = openSvc.has(st.name);
      const toggle = () => { if (openSvc.has(st.name)) openSvc.delete(st.name); else openSvc.add(st.name); drawServices(res); };
      rows.push(h('tr', { class: isOpen ? 'open' : '', onclick: toggle },
        h('td', null, h('button', { class: 'svc-name', type: 'button', 'aria-expanded': String(isOpen), onclick: (e) => { e.stopPropagation(); toggle(); } },
          h('span', { class: 'chev', 'aria-hidden': 'true' }, isOpen ? '▾' : '▸'), st.name)),
        h('td', { class: 'num' }, countFmt.format(st.requests), h('span', { class: 'muted rate' }, ` · ${fmtRate(st.requests / secs)}`)),
        h('td', null, trendBars(st.trend, 'other')),
        h('td', null, errCell(st.errors, st.requests)),
        h('td', { class: 'num' }, fmtUs(st.p50)),
        h('td', { class: 'num' }, fmtUs(st.p95)),
        h('td', { class: 'num' }, fmtUs(st.p99))));
      if (!isOpen) continue;
      rows.push(h('tr', { class: 'ops' }, h('td', { colspan: 7 },
        h('table', { class: 'optable' },
          h('thead', null, h('tr', null, ['Operation', 'Requests', 'Errors', 'p50', 'p95', 'p99'].map((t) => h('th', null, t)))),
          h('tbody', null, st.operations.map((op) => h('tr', {
            title: 'Show only these requests',
            onclick: () => addTerm(`service:${st.name.includes(' ') ? `"${st.name}"` : st.name} name:"${op.name}"`),
          },
          h('td', { class: 'opname' }, op.name),
          h('td', { class: 'num' }, countFmt.format(op.requests), h('span', { class: 'muted rate' }, ` · ${fmtRate(op.requests / secs)}`)),
          h('td', null, errCell(op.errors, op.requests)),
          h('td', { class: 'num' }, fmtUs(op.p50)),
          h('td', { class: 'num' }, fmtUs(op.p95)),
          h('td', { class: 'num' }, fmtUs(op.p99)))))),
        h('div', { class: 'actions' },
          h('button', { class: 'btn', type: 'button', onclick: () => addTerm(`service:${st.name}`) }, `Only ${st.name} requests`),
          h('a', { class: 'btn', href: '#/logs?' + q({ q: `service:${st.name}` }) }, `${st.name} logs`)))));
    }
    fill(svcBody, h('table', { class: 'hosts services' },
      h('thead', null, h('tr', null, ['Service', 'Requests', 'Over time', 'Errors', 'p50', 'p95', 'p99'].map((t) => h('th', null, t)))),
      h('tbody', null, rows)));
  }

  function drawList(traces) {
    const what = state.sort === 'slowest' ? 'slowest' : 'newest';
    listSub.textContent = traces.length ? `The ${traces.length === 1 ? '' : countFmt.format(traces.length) + ' '}${what} in the last ${app.range}` : '';
    if (!traces.length) {
      fill(listBody, state.q
        ? h('div', { class: 'empty-state' }, h('h2', null, 'No requests match'),
          h('p', null, 'Try a longer time range, or loosen the search.'),
          h('button', { class: 'btn', type: 'button', onclick: () => { searchIn.value = ''; apply(); } }, 'Clear search'))
        : h('div', { class: 'empty-state' }, h('h2', null, 'No traces yet'),
          h('p', null, 'Point any OpenTelemetry SDK or Collector at Logging Camp over HTTP. Requests show up here within seconds.'),
          h('pre', null, `OTEL_EXPORTER_OTLP_ENDPOINT=${location.origin}\nOTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf\nOTEL_EXPORTER_OTLP_HEADERS="Authorization=Bearer%20<your API key>"`)));
      return;
    }
    const longest = Math.max(1, ...traces.map((t) => t.duration));
    fill(listBody, traces.map((t) => {
      const code = httpStatus(t.attrs);
      return h('a', { class: 'trow' + (t.error ? ' lv-error' : ''), href: '#/trace/' + t.trace_id, role: 'listitem' },
        h('span', { class: 'tt num' }, logTime(Math.floor(t.start / 1000))),
        h('span', { class: 'tsvc' }, t.service),
        h('span', { class: 'tname' }, t.name, code ? h('span', { class: 'chip' }, code) : null),
        h('span', { class: 'tdur num' }, h('span', { class: 'bar' }, h('i', { style: `width:${Math.max(1, (t.duration / longest) * 100).toFixed(1)}%` })), fmtUs(t.duration)),
        h('span', { class: 'tspans muted num' }, `${t.spans} span${t.spans === 1 ? '' : 's'}`, t.services.length > 1 ? ` · ${t.services.length} services` : ''),
        h('span', { class: 'tstat' }, t.error ? status('firing', 'Error') : t.errors ? h('span', { class: 'muted' }, `${t.errors} failed inside`) : null));
    }));
  }

  return {
    nav: 'traces',
    async refresh() {
      const my = ++gen;
      const base = { q: state.q, range: rangeSeconds() + 's' };
      let svcs, list;
      try {
        [svcs, list] = await Promise.all([
          api('/api/v1/services?' + q({ ...base, buckets: 40 })),
          api('/api/v1/traces?' + q({ ...base, sort: state.sort === 'slowest' ? 'slowest' : null, limit: 100 })),
        ]);
      } catch (err) {
        if (my !== gen) return;
        if (err instanceof HTTPError && err.status === 400) {
          searchErr.textContent = err.message;
          searchErr.hidden = false;
          if (!last) drawList([]);
          return;
        }
        throw err;
      }
      if (my !== gen) return;
      searchErr.hidden = true;
      last = [svcs, list];
      drawServices(svcs);
      drawList(list.traces);
    },
  };
}

// layoutTrace orders spans as a tree, each after its parent, siblings by
// start time. Spans whose parent never arrived start their own branch.
function layoutTrace(spans) {
  const byId = new Map(spans.map((sp) => [sp.span_id, sp]));
  const kids = new Map();
  const roots = [];
  for (const sp of spans) {
    if (sp.parent_id && byId.has(sp.parent_id) && sp.parent_id !== sp.span_id) {
      if (!kids.has(sp.parent_id)) kids.set(sp.parent_id, []);
      kids.get(sp.parent_id).push(sp);
    } else roots.push(sp);
  }
  const out = [];
  const seen = new Set();
  const walk = (sp, depth) => {
    if (seen.has(sp.span_id)) return;
    seen.add(sp.span_id);
    out.push({ sp, depth, parent: byId.get(sp.parent_id) });
    for (const k of (kids.get(sp.span_id) || []).sort((a, b) => a.start - b.start)) walk(k, depth + 1);
  };
  roots.sort((a, b) => a.start - b.start).forEach((r) => walk(r, 0));
  return out;
}

function traceView(id, main, toolbar) {
  document.title = 'Trace · Logging Camp';
  const open = new Set(); // expanded span ids
  let spans = null;
  let logs = [];
  let metricHosts = new Set();
  api('/api/v1/hosts').then((r) => { metricHosts = new Set(r.map((x) => x.name)); if (spans) draw(); }).catch(() => {});
  toolbar.append(h('a', { class: 'crumb', href: tracesHash }, '← Requests'));

  const head = h('div', { class: 'card host-head trace-head' });
  const wf = h('section', { class: 'card wf' });
  const logCard = h('section', { class: 'card trace-logs', hidden: true });
  main.append(head, wf, logCard);

  function draw() {
    const rows = layoutTrace(spans);
    const t0 = Math.min(...spans.map((sp) => sp.start));
    const t1 = Math.max(...spans.map((sp) => sp.start + sp.duration));
    const total = Math.max(1, t1 - t0);
    const root = rows[0].sp;
    const services = [...new Set(rows.map((r) => r.sp.service))];
    const color = (svc) => {
      const i = services.indexOf(svc);
      return i < SVC_COLORS ? `var(--s${i + 1})` : 'var(--lv-rest)';
    };
    const failed = spans.filter((sp) => sp.error).length;
    document.title = `${root.name} · Trace · Logging Camp`;
    fill(head,
      h('div', { class: 'grow' },
        h('h1', null, root.name),
        h('div', { class: 'meta' },
          h('span', null, root.service),
          h('span', null, longFmt.format(new Date(t0 / 1000))),
          h('span', null, fmtUs(total)),
          h('span', null, `${spans.length} span${spans.length === 1 ? '' : 's'}`),
          failed ? status('firing', `${failed} failed`) : status('up', 'No errors'))),
      h('span', { class: 'chips svc-legend' }, services.map((svc) => h('span', { class: 'chip' },
        h('i', { class: 'dot', style: `background:${color(svc)}` }), svc))));

    // Logs written during a span show as ticks on its bar.
    const logsBySpan = new Map();
    for (const l of logs) {
      const sid = l.attrs?.span_id;
      if (!sid) continue;
      if (!logsBySpan.has(sid)) logsBySpan.set(sid, []);
      logsBySpan.get(sid).push(l);
    }
    const step = niceStep(total, 5);
    const ticks = [];
    for (let v = 0; v <= total + 1; v += step) ticks.push(v);
    const pos = (us) => ((us - t0) / total) * 100;
    fill(wf,
      h('div', { class: 'wf-axis', 'aria-hidden': 'true' }, h('span', { class: 'wf-axis-label' }, 'Span'), h('span', { class: 'wf-axis-dur' }, 'Duration'),
        h('div', { class: 'wf-scale' }, ticks.map((v) => h('span', { style: `left:${(v / total) * 100}%` }, fmtUs(v))))),
      h('div', { role: 'list' }, rows.map(({ sp, depth, parent }) => {
        const isOpen = open.has(sp.span_id);
        const toggle = () => { if (open.has(sp.span_id)) open.delete(sp.span_id); else open.add(sp.span_id); draw(); };
        const left = pos(sp.start), width = Math.max((sp.duration / total) * 100, 0.2);
        const marks = (logsBySpan.get(sp.span_id) || []).map((l) => h('i', {
          class: 'wf-log lv-' + (l.level || 'other'), style: `left:${pos(l.ts * 1000).toFixed(2)}%`, title: l.message.split('\n')[0].slice(0, 200),
        }));
        const crosses = !parent || parent.service !== sp.service;
        return h('div', { class: 'wf-item' + (sp.error ? ' lv-error' : '') + (isOpen ? ' open' : ''), role: 'listitem', id: 'span-' + sp.span_id },
          h('div', { class: 'wf-row', onclick: toggle },
            h('button', { class: 'wf-label', type: 'button', 'aria-expanded': String(isOpen), style: `padding-left:${8 + depth * 14}px`, onclick: (e) => { e.stopPropagation(); toggle(); } },
              sp.error ? h('span', { class: 'status firing' }, icon('firing')) : null,
              h('span', { class: 'wf-name' }, sp.name),
              crosses ? h('span', { class: 'wf-svc' }, h('i', { class: 'dot', style: `background:${color(sp.service)}` }), sp.service) : null),
            h('span', { class: 'wf-dur num' }, fmtUs(sp.duration)),
            h('div', { class: 'wf-track' },
              h('span', { class: 'wf-bar', style: `left:${left.toFixed(2)}%;width:${width.toFixed(2)}%;background:${color(sp.service)}` }),
              marks)),
          isOpen ? spanDetail(sp, t0) : null);
      })));

    if (!logs.length) { logCard.hidden = true; return; }
    logCard.hidden = false;
    const range = { from: Math.floor(t0 / 1e6) - 60, to: Math.ceil(t1 / 1e6) + 60 };
    fill(logCard,
      h('div', { class: 'card-head' }, h('div', null, h('h3', null, 'Logs from this trace'),
        h('div', { class: 'sub' }, `${countFmt.format(logs.length)} line${logs.length === 1 ? '' : 's'} with this trace ID`)),
        h('a', { class: 'btn', href: '#/logs?' + q({ q: 'trace_id:' + id, ...range }) }, 'Open in Logs')),
      h('div', { class: 'tlogs' }, logs.slice().reverse().map((l) => h('button', {
        class: 'tlog lv-' + (l.level || 'other'), type: 'button', title: l.attrs?.span_id ? 'Show the span that wrote this' : null,
        onclick: () => {
          const sid = l.attrs?.span_id;
          if (!sid || !spans.some((sp) => sp.span_id === sid)) return;
          open.add(sid);
          draw();
          document.getElementById('span-' + sid)?.scrollIntoView({ block: 'center' });
        },
      },
      h('span', { class: 'lt num' }, '+' + fmtUs(Math.max(0, l.ts * 1000 - t0))),
      h('span', { class: 'll' }, l.level || ''),
      h('span', { class: 'ls' }, shortSource(l.source)),
      h('span', { class: 'lm' }, l.message.split('\n')[0])))));
  }

  function spanDetail(sp, t0) {
    const kv = (k, v) => h('div', null, h('dt', null, k), h('dd', null, v));
    const attrs = Object.entries(sp.attrs || {}).sort((a, b) => a[0].localeCompare(b[0]));
    const at = Math.floor(sp.start / 1e6);
    const around = { from: at - 60, to: Math.ceil((sp.start + sp.duration) / 1e6) + 60 };
    const copyBtn = h('button', {
      class: 'btn', type: 'button',
      onclick: async () => {
        try { await navigator.clipboard.writeText(sp.span_id); copyBtn.textContent = 'Copied'; } catch { copyBtn.textContent = 'Can’t copy here'; }
        setTimeout(() => { copyBtn.textContent = 'Copy span ID'; }, 1500);
      },
    }, 'Copy span ID');
    const quote = (v) => (/[\s"]/.test(v) ? `"${v.replace(/"/g, '')}"` : v);
    return h('div', { class: 'logdetail' },
      sp.status ? h('pre', { class: 'msg' }, sp.status) : null,
      h('dl', { class: 'meta' },
        kv('Service', sp.service),
        kv('Kind', sp.kind),
        kv('Started', `+${fmtUs(sp.start - t0)} · ${longFmt.format(new Date(sp.start / 1000))}`),
        kv('Duration', fmtUs(sp.duration)),
        sp.host ? kv('Host', metricHosts.has(sp.host) ? h('a', { href: '#/host/' + encodeURIComponent(sp.host) + '?at=' + at }, sp.host) : sp.host) : null,
        kv('Status', sp.error ? status('firing', 'Error') : 'OK'),
        kv('Span ID', h('span', { class: 'mono' }, sp.span_id))),
      attrs.length ? h('div', { class: 'fields-title' }, 'Attributes') : null,
      attrs.length ? h('dl', { class: 'meta fields' }, attrs.map(([k, v]) => kv(k, h('span', { class: 'fv' }, v)))) : null,
      sp.events?.length ? h('div', { class: 'fields-title' }, 'Events') : null,
      sp.events?.length ? h('dl', { class: 'meta fields' }, sp.events.map((e) => kv('+' + fmtUs(Math.max(0, e.time - t0)),
        h('span', { class: 'fv' }, h('b', null, e.name),
          Object.entries(e.attrs || {}).filter(([k]) => k !== 'exception.stacktrace').map(([k, v]) => h('span', { class: 'kv' }, h('span', { class: 'k' }, k + '='), v)),
          e.attrs?.['exception.stacktrace'] ? h('pre', { class: 'msg' }, e.attrs['exception.stacktrace']) : null)))) : null,
      h('div', { class: 'actions' },
        h('a', { class: 'btn', href: '#/logs?' + q({ q: 'span_id:' + sp.span_id, ...around }) }, 'Logs from this span'),
        sp.host && metricHosts.has(sp.host) ? h('a', { class: 'btn', href: `#/host/${encodeURIComponent(sp.host)}?at=${at}` }, 'Host metrics at this time') : null,
        h('a', { class: 'btn', href: '#/traces?' + q({ q: `service:${quote(sp.service)} name:${quote(sp.name)}` }) }, 'Requests like this'),
        copyBtn));
  }

  return {
    nav: 'traces',
    async refresh() {
      // A finished trace doesn't change; a young one may still be arriving.
      if (spans && Date.now() - Math.max(...spans.map((sp) => sp.start / 1000)) > 120000) return;
      let res;
      try {
        res = await api('/api/v1/traces/' + encodeURIComponent(id));
      } catch (err) {
        if (err instanceof HTTPError && (err.status === 404 || err.status === 400)) {
          fill(wf, h('div', { class: 'empty-state' }, h('h2', null, 'No spans for this trace'),
            h('p', null, err.status === 400 ? 'This isn’t a trace ID.' : 'It may be older than the retention, or the app doesn’t send traces yet.'),
            h('a', { class: 'btn', href: tracesHash }, 'Back to requests')));
          return;
        }
        throw err;
      }
      if (spans && res.spans.length === spans.length) return;
      spans = res.spans;
      const t0 = Math.min(...spans.map((sp) => sp.start)), t1 = Math.max(...spans.map((sp) => sp.start + sp.duration));
      try {
        const lr = await api('/api/v1/logs?' + q({ q: 'trace_id:' + id, from: Math.floor(t0 / 1e6) - 300, to: Math.ceil(t1 / 1e6) + 300, limit: 500 }));
        logs = lr.lines;
      } catch { logs = []; }
      draw();
    },
  };
}

function initTheme() {
  const btn = document.getElementById('theme');
  const apply = (t) => {
    if (t) document.documentElement.dataset.theme = t; else delete document.documentElement.dataset.theme;
    const dark = t ? t === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
    btn.replaceChildren(icon(dark ? 'sun' : 'moon'));
    btn.setAttribute('aria-label', dark ? 'Switch to light theme' : 'Switch to dark theme');
    btn.title = btn.getAttribute('aria-label');
    // Charts read colors through CSS variables, so nothing to redraw.
  };
  apply(store('theme'));
  btn.addEventListener('click', () => {
    const dark = document.documentElement.dataset.theme
      ? document.documentElement.dataset.theme === 'dark'
      : matchMedia('(prefers-color-scheme: dark)').matches;
    const next = dark ? 'light' : 'dark';
    store('theme', next);
    apply(next);
  });
}

function initLive() {
  const live = document.querySelector('.live');
  const btn = live.querySelector('button');
  btn.addEventListener('click', () => {
    app.paused = !app.paused;
    live.classList.toggle('paused', app.paused);
    btn.textContent = app.paused ? 'Resume' : 'Pause';
    btn.setAttribute('aria-pressed', String(app.paused));
    if (!app.paused) refresh();
  });
  setInterval(() => { if (!app.paused && !document.hidden) refresh(); }, 10000);
  document.addEventListener('visibilitychange', () => { if (!document.hidden && !app.paused) refresh(); });
}

initTheme();
initLive();
window.addEventListener('hashchange', route);
route();
