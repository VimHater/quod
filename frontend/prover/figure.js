// Draws the assistant's pictures as SVG. The server has worked out all
// coordinates (internal/figure); text is only ever set as text.
"use strict";

const Figure = (() => {
  const NS = "http://www.w3.org/2000/svg";
  const svg = (tag, attrs = {}, ...kids) => {
    const n = document.createElementNS(NS, tag);
    for (const [k, v] of Object.entries(attrs)) if (v !== undefined && v !== false) n.setAttribute(k, v);
    for (const k of kids) if (k) n.append(k);
    return n;
  };
  const html = (tag, cls, ...kids) => { const n = document.createElement(tag); if (cls) n.className = cls; n.append(...kids); return n; };
  const GREEK = { alpha: "α", beta: "β", gamma: "γ", delta: "δ", theta: "θ", lambda: "λ", mu: "μ", pi: "π", phi: "φ", omega: "ω", Gamma: "Γ", Delta: "Δ", Omega: "Ω", varphi: "φ", circ: "°", cdot: "·", le: "≤", leq: "≤", ge: "≥", geq: "≥", emptyset: "∅", subseteq: "⊆", infty: "∞" };
  const num = (v) => { const a = Math.abs(v); return a !== 0 && (a >= 1e6 || a < 1e-3) ? v.toExponential(1) : String(Number(v.toPrecision(4))); };

  // label is SVG text; "A_1" and "x^2" get a real sub- or superscript.
  function label(text, attrs) {
    const plain = text.replace(/\\\(|\\\)|\$/g, "").replace(/\\([A-Za-z]+)/g, (m, n) => GREEK[n] ?? n).replace(/\\([{}])/g, (_, b) => (b === "{" ? "\u0001" : "\u0002"));
    const t = svg("text", attrs);
    let last = 0, shift = 0;
    const put = (s, dy, small) => {
      s = s.replace(/[{}]/g, "").replace(/\u0001/g, "{").replace(/\u0002/g, "}");
      if (!s) return;
      const span = svg("tspan", { dy: dy - shift || undefined, "font-size": small ? "72%" : undefined });
      span.textContent = s; shift = dy; t.append(span);
    };
    for (const m of plain.matchAll(/([_^])(\{[^{}]*\}|[A-Za-z0-9α-ω+-])/g)) {
      put(plain.slice(last, m.index), 0);
      put(m[2], m[1] === "_" ? 4 : -5, true);
      last = m.index + m[0].length;
    }
    put(plain.slice(last), 0);
    return t;
  }

  function ticks(lo, hi, room) {
    const raw = (hi - lo) / Math.max(2, room), p = 10 ** Math.floor(Math.log10(raw));
    const step = [1, 2, 5, 10].map((k) => k * p).find((s) => s >= raw);
    const out = [];
    for (let i = Math.ceil(lo / step); i * step <= hi + step * 1e-9 && out.length < 40; i++) out.push(i * step);
    return out;
  }

  const cls = (base, m) => base + (m.c ? " c" + m.c : "") + (m.d ? " dashed" : "");
  const text = (s) => s.length * 7.5 + 4; // rough width in px

  let serial = 0;

  function plane(fig, width) {
    const M = fig.axes ? { l: 40, r: 12, t: 10, b: 24 } : { l: 14, r: 14, t: 12, b: 12 };
    const dx = fig.x[1] - fig.x[0], dy = fig.y[1] - fig.y[0], maxH = 420;
    let w = Math.min(width, 620) - M.l - M.r, h = fig.equal ? w * dy / dx : Math.min(w * 0.62, maxH);
    if (fig.equal && h > maxH) { w = Math.max(w * maxH / h, 40); h = maxH; }
    h = Math.max(h, 40);
    const W = w + M.l + M.r, H = h + M.t + M.b;
    const X = (x) => M.l + (x - fig.x[0]) / dx * w, Y = (y) => M.t + (fig.y[1] - y) / dy * h;
    const P = (p) => [X(p[0]), Y(p[1])];
    const root = svg("svg", { width: W, height: H, viewBox: `0 0 ${W} ${H}` });
    const id = "fig" + ++serial;
    root.append(svg("defs", {}, svg("clipPath", { id }, svg("rect", { x: M.l, y: M.t, width: w, height: h }))));
    if (fig.axes) {
      const g = svg("g", { class: "axes" });
      const zero = (lo, hi) => (lo <= 0 && hi >= 0 ? 0 : null);
      for (const t of ticks(...fig.x, w / 70)) {
        g.append(svg("line", { class: "grid", x1: X(t), x2: X(t), y1: M.t, y2: M.t + h }));
        const l = svg("text", { x: X(t), y: M.t + h + 16, "text-anchor": "middle" }); l.textContent = num(t); g.append(l);
      }
      for (const t of ticks(...fig.y, h / 45)) {
        g.append(svg("line", { class: "grid", x1: M.l, x2: M.l + w, y1: Y(t), y2: Y(t) }));
        const l = svg("text", { x: M.l - 6, y: Y(t) + 4, "text-anchor": "end" }); l.textContent = num(t); g.append(l);
      }
      if (zero(...fig.x) !== null) g.append(svg("line", { class: "axis", x1: X(0), x2: X(0), y1: M.t, y2: M.t + h }));
      if (zero(...fig.y) !== null) g.append(svg("line", { class: "axis", x1: M.l, x2: M.l + w, y1: Y(0), y2: Y(0) }));
      root.append(g);
    }
    const body = svg("g", { "clip-path": `url(#${id})` }), over = svg("g");
    root.append(body, over);

    const lines = [], labels = [], late = []; // what labels should stay clear of
    if (fig.axes) lines.push([[X(0), M.t], [X(0), M.t + h]], [[M.l, Y(0)], [M.l + w, Y(0)]]);
    const arrow = (a, b, m) => {
      const d = Math.hypot(b[0] - a[0], b[1] - a[1]) || 1, ux = (b[0] - a[0]) / d, uy = (b[1] - a[1]) / d;
      const at = (k, s) => `${b[0] - ux * k - uy * s},${b[1] - uy * k + ux * s}`;
      return svg("polygon", { class: cls("tip", m), points: `${b[0]},${b[1]} ${at(10, 4.5)} ${at(10, -4.5)}` });
    };
    const nodeSize = (m) => Math.max(15, text(m.l) / 2 + 5);
    const nodes = fig.marks.filter((m) => m.t === "node").map((m) => ({ at: P(m.p[0]), rx: nodeSize(m) }));
    const rim = (from, to) => { // where a line from from meets the node at to
      const n = nodes.find((n) => Math.hypot(n.at[0] - to[0], n.at[1] - to[1]) < 1);
      const d = Math.hypot(from[0] - to[0], from[1] - to[1]) || 1, ux = (from[0] - to[0]) / d, uy = (from[1] - to[1]) / d;
      const k = n ? 1 / Math.max(Math.hypot(ux / n.rx, uy / 15), 1e-9) : 0;
      return [to[0] + ux * Math.min(k, d / 2), to[1] + uy * Math.min(k, d / 2)];
    };
    for (const m of fig.marks) {
      if (m.t === "path") {
        let d = "", pen = false;
        for (const p of m.p) { if (!p.length) { pen = false; continue; } const q = P(p); d += `${pen ? "L" : "M"}${q[0].toFixed(1)} ${q[1].toFixed(1)}`; pen = true; }
        body.append(svg("path", { class: cls("line", m), d }));
        const step = m.p.length < 40 ? 1 : 5;
        for (let i = step; i < m.p.length; i += step) if (m.p[i - step].length && m.p[i].length) lines.push([P(m.p[i - step]), P(m.p[i])]);
        if (m.a && m.p.length === 2) body.append(arrow(P(m.p[0]), P(m.p[1]), m));
        if (m.l && !m.k) { // beside the middle of its first side
          const a = P(m.p[0]), b = P(m.p[1]); late.push([m, [(a[0] + b[0]) / 2, (a[1] + b[1]) / 2], 8]);
        }
      } else if (m.t === "fill") {
        body.append(svg("polygon", { class: cls("fill", m), points: m.p.map((p) => P(p).map((v) => v.toFixed(1)).join()).join(" ") }));
      } else if (m.t === "circle") {
        const [x, y] = P(m.p[0]);
        body.append(svg("ellipse", { class: cls("line", m), cx: x, cy: y, rx: m.r / dx * w, ry: m.r / dy * h }));
        const n = 48, at = (i) => [x + m.r / dx * w * Math.cos(i * 2 * Math.PI / n), y + m.r / dy * h * Math.sin(i * 2 * Math.PI / n)];
        for (let i = 0; i < n; i++) lines.push([at(i), at(i + 1)]);
        if (m.l) late.push([m, at(42), 8]);
      } else if (m.t === "angle") {
        const [a, o, b] = m.p.map(P);
        const u = Math.atan2(a[1] - o[1], a[0] - o[0]), v = Math.atan2(b[1] - o[1], b[0] - o[0]);
        const room = Math.min(Math.hypot(a[0] - o[0], a[1] - o[1]), Math.hypot(b[0] - o[0], b[1] - o[1])) * 0.4, r = Math.min(m.s ? 11 : 20, room);
        const at = (t, k) => [o[0] + k * Math.cos(t), o[1] + k * Math.sin(t)];
        const A = at(u, r), B = at(v, r), turn = ((v - u) % (2 * Math.PI) + 3 * Math.PI) % (2 * Math.PI) - Math.PI;
        body.append(svg("path", { class: cls("line thin", m), d: m.s ? `M${A}L${[A[0] + B[0] - o[0], A[1] + B[1] - o[1]]}L${B}` : `M${A}A${r} ${r} 0 0 ${turn > 0 ? 1 : 0} ${B}` }));
        if (m.l) over.append(label(m.l, { x: at(u + turn / 2, r + 13)[0], y: at(u + turn / 2, r + 13)[1] + 4, "text-anchor": "middle" }));
      } else if (m.t === "edge") {
        const a = P(m.p[0]), b = P(m.p[1]), s = rim(b, a), e = rim(a, b);
        body.append(svg("line", { class: cls("line", m), x1: s[0], y1: s[1], x2: e[0], y2: e[1] }));
        if (m.a) body.append(arrow(s, e, m));
        lines.push([s, e]);
        if (m.l) late.push([m, [(s[0] + e[0]) / 2, (s[1] + e[1]) / 2], 7]);
      } else if (m.t === "dots") {
        for (const p of m.p) {
          const [x, y] = P(p), tip = svg("title"); tip.textContent = `n = ${num(p[0])}: ${num(p[1])}`;
          body.append(svg("circle", { class: cls("dot", m), cx: x, cy: y, r: m.p.length > 60 ? 2.5 : 4 }, tip));
        }
      } else if (m.t === "node") {
        const [x, y] = P(m.p[0]), rx = nodeSize(m);
        over.append(svg("rect", { class: cls("node", m), x: x - rx, y: y - 15, width: 2 * rx, height: 30, rx: 15 }),
          label(m.l, { x, y: y + 4.5, "text-anchor": "middle" }));
        labels.push([x, y, rx, 15]);
      } else if (m.t === "dot") {
        const [x, y] = P(m.p[0]), tip = svg("title"); tip.textContent = `${m.l} (${num(m.p[0][0])}, ${num(m.p[0][1])})`;
        over.append(svg("circle", { class: cls("dot", m), cx: x, cy: y, r: 4 }, tip));
        labels.push([x, y, 5, 5]);
        late.push([m, [x, y], 9]);
      }
    }
    // Labels last: each goes where it covers least.
    const mid = late.length ? late.reduce((s, [, p]) => [s[0] + p[0] / late.length, s[1] + p[1] / late.length], [0, 0]) : [0, 0];
    for (const [m, [x, y], gap] of late) {
      const hw = text(m.l.replace(/\\[()]|[{}_^]/g, "")) / 2, hh = 8;
      let best = null;
      for (let i = 0; i < 16; i++) {
        const t = i * Math.PI / 8, c = Math.cos(t), s = Math.sin(t);
        const cx = x + c * (gap + hw), cy = y + s * (gap + hh);
        let bad = 1 - (c * (x - mid[0]) + s * (y - mid[1])) / (Math.hypot(x - mid[0], y - mid[1]) || 1);
        if (cx - hw < 0 || cx + hw > W || cy - hh < 0 || cy + hh > H) bad += 50;
        for (const [ox, oy, ow, oh] of labels) if (Math.abs(cx - ox) < hw + ow && Math.abs(cy - oy) < hh + oh) bad += 20;
        for (const [a, b] of lines) if (crosses(a, b, cx, cy, hw - 1, hh - 1)) bad += 5;
        if (!best || bad < best.bad - 1e-9) best = { bad, cx, cy };
      }
      labels.push([best.cx, best.cy, hw, hh]);
      over.append(label(m.l, { x: best.cx, y: best.cy + 4.5, "text-anchor": "middle", class: "name" }));
    }
    const curves = fig.marks.filter((m) => m.f);
    const box = html("div", "fig-plot", root);
    if (curves.length) hover(box, root, curves, { X, Y, M, w, h, fig, dx });
    return box;
  }

  // crosses reports whether segment ab meets the box around (x, y).
  function crosses(a, b, x, y, hw, hh) {
    let t0 = 0, t1 = 1;
    for (const [p, d, lo, hi] of [[a[0], b[0] - a[0], x - hw, x + hw], [a[1], b[1] - a[1], y - hh, y + hh]]) {
      if (Math.abs(d) < 1e-9) { if (p < lo || p > hi) return false; continue; }
      const u = (lo - p) / d, v = (hi - p) / d;
      t0 = Math.max(t0, Math.min(u, v)); t1 = Math.min(t1, Math.max(u, v));
    }
    return t0 <= t1;
  }

  // hover shows the functions' values at the pointer.
  function hover(box, root, curves, { X, Y, M, w, h, fig, dx }) {
    const line = svg("line", { class: "cursor", y1: M.t, y2: M.t + h, visibility: "hidden" });
    const dots = curves.map((m) => svg("circle", { class: "dot c" + m.c, r: 4, visibility: "hidden" }));
    root.append(line, ...dots);
    const tip = html("div", "fig-tip"); tip.hidden = true; box.append(tip);
    const hide = () => { tip.hidden = true; for (const n of [line, ...dots]) n.setAttribute("visibility", "hidden"); };
    root.addEventListener("pointerleave", hide);
    root.addEventListener("pointermove", (e) => {
      const r = root.getBoundingClientRect(), px = e.clientX - r.left;
      if (px < M.l || px > M.l + w) return hide();
      const x = fig.x[0] + (px - M.l) / w * dx;
      line.setAttribute("x1", px); line.setAttribute("x2", px); line.setAttribute("visibility", "visible");
      const rows = [html("div", "", "x = " + num(x))];
      curves.forEach((m, i) => {
        let near = null;
        for (const p of m.p) if (p.length && (!near || Math.abs(p[0] - x) < Math.abs(near[0] - x))) near = p;
        const on = near && Math.abs(near[0] - x) < dx / 100, y = on && Y(near[1]);
        const seen = on && y >= M.t && y <= M.t + h;
        dots[i].setAttribute("visibility", seen ? "visible" : "hidden");
        if (seen) { dots[i].setAttribute("cx", X(near[0])); dots[i].setAttribute("cy", y); }
        rows.push(html("div", "", html("span", "swatch c" + m.c), on ? num(near[1]) : "–"));
      });
      tip.replaceChildren(...rows); tip.hidden = false;
      tip.style.left = (px > r.width / 2 ? px - tip.offsetWidth - 10 : px + 10) + "px";
      tip.style.top = M.t + 4 + "px";
    });
  }

  const fit = (s, px) => (text(s) <= px ? s : s.slice(0, Math.max(3, Math.floor(px / 7.5) - 1)) + "…"); // the tooltip has it whole

  function bars(fig, width) {
    const W = Math.min(width, 620), n = fig.bars.length;
    const lo = Math.min(0, ...fig.bars.map((b) => b.v)), hi = Math.max(0, ...fig.bars.map((b) => b.v)), span = hi - lo || 1;
    const wide = Math.max(...fig.bars.map((b) => text(b.l))), across = wide > (W - 20) / n;
    const H = across ? n * 26 + 12 : 240, root = svg("svg", { width: W, height: H, viewBox: `0 0 ${W} ${H}` });
    const left = Math.min(wide + 8, W * 0.4), room = across ? W - left - 60 : H - 24 - 36;
    const at = (v) => (across ? left + (v - lo) / span * room : 20 + (hi - v) / span * room);
    const slot = across ? 26 : (W - 20) / n, thick = Math.max(Math.min(slot - 2, across ? 18 : 48), 2);
    fig.bars.forEach((b, i) => {
      const mid = across ? 6 + slot * (i + 0.5) : 10 + slot * (i + 0.5), a = at(0), z = at(b.v), len = Math.abs(z - a), r = Math.min(4, len, thick / 2);
      const s = Math.sign(z - a) || 1, t = thick / 2;
      const d = across ? `M${a} ${mid - t}H${z - s * r}Q${z} ${mid - t} ${z} ${mid - t + r}V${mid + t - r}Q${z} ${mid + t} ${z - s * r} ${mid + t}H${a}Z`
        : `M${mid - t} ${a}V${z - s * r}Q${mid - t} ${z} ${mid - t + r} ${z}H${mid + t - r}Q${mid + t} ${z} ${mid + t} ${z - s * r}V${a}Z`;
      const tip = svg("title"); tip.textContent = `${b.l}: ${num(b.v)}`;
      root.append(svg("path", { class: "bar c1", d }, tip));
      const name = across ? label(fit(b.l, left - 12), { x: left - 8, y: mid + 4.5, "text-anchor": "end" }) : label(b.l, { x: mid, y: H - 8, "text-anchor": "middle" });
      const val = svg("text", across ? { x: Math.max(z, a) + 6, y: mid + 4.5, class: "value" } : { x: mid, y: Math.min(z, a) - 6, "text-anchor": "middle", class: "value" });
      val.textContent = num(b.v);
      root.append(name); if (across || slot > 26) root.append(val);
    });
    root.append(svg("line", across ? { class: "axis", x1: at(0), x2: at(0), y1: 4, y2: H - 4 } : { class: "axis", x1: 10, x2: W - 10, y1: at(0), y2: at(0) }));
    return html("div", "fig-plot", root);
  }

  // draw returns the picture described by json as an element. rich renders
  // text with LaTeX into an element.
  function draw(json, caption, rich) {
    const box = html("figure", "figure"), stage = html("div", "fig-stage");
    let fig;
    try { fig = JSON.parse(json); } catch { fig = null; }
    if (!fig || !(fig.bars || fig.marks)) { box.append(html("p", "muted", "This picture cannot be shown.")); return box; }
    box.append(stage);
    const keys = (fig.marks || []).filter((m) => m.k && m.l);
    if (keys.length) {
      box.append(html("div", "fig-legend", ...keys.map((m) => {
        const name = html("span");
        if (m.l.includes("\\(")) rich(name, m.l); else name.textContent = m.l;
        return html("span", "key", html("span", `swatch c${m.c}${m.t === "path" ? "" : " block"}${m.d ? " dashed" : ""}`), name);
      })));
    }
    const text = html("span"); rich(text, caption || "");
    box.append(html("figcaption", "", text, html("span", "fig-note", "Illustration, not checked by Lean")));
    let drawn = 0;
    const render = () => {
      const w = Math.floor(stage.clientWidth);
      if (w < 60 || w === drawn) return;
      drawn = w;
      try {
        const plot = fig.bars ? bars(fig, w) : plane(fig, w);
        const s = plot.querySelector("svg"); s.setAttribute("role", "img"); s.setAttribute("aria-label", (caption || "Picture").replace(/\\[()]/g, ""));
        stage.replaceChildren(plot);
      } catch (e) { console.error(e); stage.replaceChildren(html("p", "muted", "This picture cannot be shown.")); }
    };
    new ResizeObserver(render).observe(stage);
    box.render = render; // for once it is in the page
    return box;
  }

  return { draw };
})();
