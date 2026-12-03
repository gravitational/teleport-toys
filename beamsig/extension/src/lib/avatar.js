// Robot generator: designed and written by Jeff. as
// tools/avatar/teleport_avatar.py. This file is its JS port.
//
// Deterministic seed -> robot avatar SVG (a Teleport-mascot-flavoured
// "gravatar"). Faithful JS port of tools/avatar/teleport_avatar.py (VERSION
// v2); that file is the source of truth. test/avatar-golden.json holds SVGs
// rendered by the Python and test/run-tests.mjs checks this port byte-for-byte,
// so edit both together and regenerate with tools/avatar/make-golden.py.
//
// Used to give each beam a recognisable face, seeded by `<cluster>/<beam UUID>`. It is
// decoration for recognition only: it carries no information and attests to
// nothing.
//
// Output is built only from constants and integers, never from the seed, so
// it is safe to assign to innerHTML.
(function (root) {
  "use strict";

  const ns = (root.Beamsig = root.Beamsig || {});

  const VERSION = "v2";
  const SIZE = 128;

  const P = (name, value, weight = 1, meta = null) => ({ name, value, weight, meta });

  // ---- sync SHA-256 (WebCrypto is async; rendering is sync) -------------------
  const K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ]);

  function sha256(msg) {
    const rotr = (x, n) => (x >>> n) | (x << (32 - n));
    const h = new Uint32Array([
      0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
    ]);
    const len = msg.length;
    const padded = new Uint8Array(((len + 9 + 63) >> 6) << 6);
    padded.set(msg);
    padded[len] = 0x80;
    const dv = new DataView(padded.buffer);
    dv.setUint32(padded.length - 8, Math.floor((len * 8) / 0x100000000));
    dv.setUint32(padded.length - 4, (len * 8) >>> 0);
    const w = new Uint32Array(64);
    for (let off = 0; off < padded.length; off += 64) {
      for (let i = 0; i < 16; i++) w[i] = dv.getUint32(off + i * 4);
      for (let i = 16; i < 64; i++) {
        const s0 = rotr(w[i - 15], 7) ^ rotr(w[i - 15], 18) ^ (w[i - 15] >>> 3);
        const s1 = rotr(w[i - 2], 17) ^ rotr(w[i - 2], 19) ^ (w[i - 2] >>> 10);
        w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
      }
      let [a, b, c, d, e, f, g, hh] = h;
      for (let i = 0; i < 64; i++) {
        const S1 = rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25);
        const ch = (e & f) ^ (~e & g);
        const t1 = (hh + S1 + ch + K[i] + w[i]) >>> 0;
        const S0 = rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22);
        const maj = (a & b) ^ (a & c) ^ (b & c);
        const t2 = (S0 + maj) >>> 0;
        hh = g; g = f; f = e; e = (d + t1) >>> 0;
        d = c; c = b; b = a; a = (t1 + t2) >>> 0;
      }
      h[0] += a; h[1] += b; h[2] += c; h[3] += d;
      h[4] += e; h[5] += f; h[6] += g; h[7] += hh;
    }
    const out = new Uint8Array(32);
    const odv = new DataView(out.buffer);
    for (let i = 0; i < 8; i++) odv.setUint32(i * 4, h[i]);
    return out;
  }

  // ---- color helpers ----------------------------------------------------------
  const rgb = (h) => {
    h = h.replace(/^#/, "");
    return [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16));
  };

  // Python's round() is half-to-even; Math.round is half-up. Match Python.
  function pyRound(x) {
    const f = Math.floor(x);
    const d = x - f;
    if (d < 0.5) return f;
    if (d > 0.5) return f + 1;
    return f % 2 === 0 ? f : f + 1;
  }

  function mix(a, b, t) {
    const ra = rgb(a);
    const rb = rgb(b);
    return (
      "#" +
      ra
        .map((x, i) => pyRound(x + (rb[i] - x) * t).toString(16).toUpperCase().padStart(2, "0"))
        .join("")
    );
  }

  // ---- color axes -------------------------------------------------------------
  const BASES = [
    P("light", { body: "#E6E8EF", shade: "#B9BECC", face: "#23252F", ink: "#2A2D3A" }, 3),
    P("silver", { body: "#CDD1DC", shade: "#9CA2B3", face: "#1F2129", ink: "#262833" }, 3),
    P("steel", { body: "#9AA0AF", shade: "#6E7485", face: "#1B1D25", ink: "#1E2029" }, 2),
    P("graphite", { body: "#4E5363", shade: "#363A47", face: "#15161D", ink: "#E6E8EF" }, 2),
    P("solid", { solid: true }, 1),
  ];

  const HIGHLIGHTS = [
    P("violet", "#7B5CFF"),
    P("teal", "#00BFA6"),
    P("coral", "#FF6257"),
    P("amber", "#FFB020"),
    P("sky", "#35A2FF"),
    P("magenta", "#E14FD0"),
    P("lime", "#5FCB4B"),
  ];

  const TINTS = [P("neutral", 0.0), P("tinted", 0.28)];

  function buildPalette(base, hl, tint) {
    const h = hl.value;
    let p;
    if (base.value.solid) {
      p = {
        body: h, shade: mix(h, "#000000", 0.28), accent: "#F2F3F7", glow: "#FFFFFF",
        face: "#1B1D25", ink: "#1B1D25",
      };
    } else {
      const b = base.value;
      p = {
        body: b.body, shade: mix(b.shade, h, tint.value), accent: h,
        glow: mix(h, "#FFFFFF", 0.35), face: b.face, ink: b.ink,
      };
    }
    p.bg = mix("#F4F5F8", h, 0.14);
    return p;
  }

  // ---- geometry ---------------------------------------------------------------
  const HEADS = [
    P("square", (f) => `<rect x="24" y="28" width="80" height="64" rx="12" fill="${f}"/>`, 1, { top: 28, bottom: 92, left: 24, right: 104 }),
    P("round", (f) => `<rect x="22" y="30" width="84" height="60" rx="30" fill="${f}"/>`, 1, { top: 30, bottom: 90, left: 22, right: 106 }),
    P("tall", (f) => `<rect x="30" y="22" width="68" height="72" rx="16" fill="${f}"/>`, 1, { top: 22, bottom: 94, left: 30, right: 98 }),
    P("dome", (f) => `<path d="M24 92 V62 A40 40 0 0 1 104 62 V92 Z" fill="${f}"/>`, 1, { top: 22, bottom: 92, left: 24, right: 104 }),
  ];

  const BODIES = [
    P("block", (p) =>
      `<rect x="34" y="92" width="60" height="44" rx="10" fill="${p.body}"/>` +
      `<rect x="34" y="92" width="60" height="7" fill="${p.shade}"/>` +
      `<rect x="44" y="108" width="40" height="5" rx="2.5" fill="${p.accent}"/>`),
    P("shoulders", (p) =>
      `<rect x="14" y="98" width="100" height="40" rx="20" fill="${p.body}"/>` +
      `<rect x="48" y="96" width="32" height="10" rx="5" fill="${p.accent}"/>` +
      `<rect x="14" y="118" width="100" height="20" fill="${p.shade}"/>`),
    P("chest-light", (p) =>
      `<rect x="56" y="88" width="16" height="14" fill="${p.shade}"/>` +
      `<rect x="28" y="98" width="72" height="40" rx="12" fill="${p.body}"/>` +
      `<circle cx="64" cy="114" r="8" fill="${p.face}"/>` +
      `<circle cx="64" cy="114" r="4.5" fill="${p.accent}"/>`),
    P("panel", (p) =>
      `<rect x="28" y="96" width="72" height="40" rx="8" fill="${p.body}"/>` +
      `<rect x="38" y="104" width="52" height="14" rx="4" fill="${p.shade}"/>` +
      `<rect x="43" y="108" width="12" height="6" rx="2" fill="${p.accent}"/>` +
      `<rect x="59" y="108" width="12" height="6" rx="2" fill="${p.glow}"/>` +
      `<rect x="75" y="108" width="10" height="6" rx="2" fill="${p.accent}"/>`),
  ];

  const ANTENNAE = [
    P("none", () => ""),
    P("ball", (p) =>
      `<line x1="64" y1="36" x2="64" y2="12" stroke="${p.shade}" stroke-width="4"/>` +
      `<circle cx="64" cy="11" r="6" fill="${p.accent}"/>`, 2),
    P("twin", (p) =>
      `<path d="M48 36 L40 13 M80 36 L88 13" stroke="${p.shade}" stroke-width="4" stroke-linecap="round"/>` +
      `<circle cx="40" cy="12" r="4.5" fill="${p.accent}"/><circle cx="88" cy="12" r="4.5" fill="${p.accent}"/>`),
    P("bolt", (p) =>
      `<polyline points="64,36 64,22 71,16 58,9" fill="none" stroke="${p.accent}" ` +
      `stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/>`),
    P("dish", (p) =>
      `<line x1="64" y1="36" x2="64" y2="18" stroke="${p.shade}" stroke-width="4"/>` +
      `<path d="M51 16 A13 13 0 0 0 77 16 Z" fill="${p.accent}"/>`),
  ];

  const EARS = [
    P("none", () => ""),
    P("bolts", (p) =>
      [18, 110]
        .map((x) => `<circle cx="${x}" cy="60" r="8" fill="${p.shade}"/><circle cx="${x}" cy="60" r="3.5" fill="${p.accent}"/>`)
        .join("")),
    P("fins", (p) =>
      `<rect x="11" y="46" width="16" height="28" rx="5" fill="${p.shade}"/>` +
      `<rect x="101" y="46" width="16" height="28" rx="5" fill="${p.shade}"/>` +
      `<rect x="15" y="52" width="4" height="16" rx="2" fill="${p.accent}"/>` +
      `<rect x="109" y="52" width="4" height="16" rx="2" fill="${p.accent}"/>`),
    P("nubs", (p) =>
      `<rect x="12" y="55" width="14" height="10" rx="3" fill="${p.accent}"/>` +
      `<rect x="102" y="55" width="14" height="10" rx="3" fill="${p.accent}"/>`),
  ];

  const DETAILS = [
    P("none", () => "", 2),
    P("top-stripe", (p, hm) => `<rect x="0" y="${hm.top}" width="128" height="8" fill="${p.accent}"/>`),
    P("side-plates", (p, hm) =>
      `<rect x="0" y="0" width="${hm.left + 9}" height="128" fill="${p.shade}"/>` +
      `<rect x="${hm.right - 9}" y="0" width="${128 - hm.right + 9}" height="128" fill="${p.shade}"/>` +
      `<rect x="${hm.left + 9}" y="0" width="2" height="128" fill="${p.accent}"/>` +
      `<rect x="${hm.right - 11}" y="0" width="2" height="128" fill="${p.accent}"/>`),
    P("cheeks", (p) =>
      `<circle cx="37" cy="76" r="4.5" fill="${p.accent}"/>` +
      `<circle cx="91" cy="76" r="4.5" fill="${p.accent}"/>`),
  ];

  const FACES = [
    P("screen", (p) => `<rect x="33" y="44" width="62" height="29" rx="11" fill="${p.face}"/>`, 3, { eye: "glow", pupil: "face" }),
    P("bare", () => "", 2, { eye: "ink", pupil: "accent" }),
    P("band", (p) => `<rect x="0" y="46" width="128" height="25" fill="${p.accent}"/>`, 1, { eye: "face", pupil: "glow", clip: true }),
  ];

  const EYES = [
    P("dots", (p) => `<circle cx="48" cy="58" r="8" fill="${p.eye}"/><circle cx="80" cy="58" r="8" fill="${p.eye}"/>`),
    P("ring", (p) =>
      [47, 81]
        .map((x) => `<circle cx="${x}" cy="58" r="9.5" fill="${p.eye}"/><circle cx="${x}" cy="59" r="4" fill="${p.pupil}"/>`)
        .join("")),
    P("visor", (p) =>
      `<rect x="38" y="51" width="52" height="15" rx="7.5" fill="${p.eye}"/>` +
      `<rect x="47" y="55" width="10" height="7" rx="3" fill="${p.pupil}"/>` +
      `<rect x="71" y="55" width="10" height="7" rx="3" fill="${p.pupil}"/>`),
    P("happy", (p) =>
      `<path d="M40 62 Q48 51 56 62 M72 62 Q80 51 88 62" fill="none" stroke="${p.eye}" ` +
      `stroke-width="5.5" stroke-linecap="round"/>`),
    P("cyclops", (p) => `<circle cx="64" cy="58" r="12" fill="${p.eye}"/><circle cx="64" cy="58" r="5" fill="${p.pupil}"/>`),
    P("square", (p) =>
      `<rect x="40" y="50" width="16" height="16" rx="4" fill="${p.eye}"/>` +
      `<rect x="72" y="50" width="16" height="16" rx="4" fill="${p.eye}"/>`),
  ];

  const MOUTHS = [
    P("line", (p) => `<rect x="50" y="78" width="28" height="5" rx="2.5" fill="${p.accent}"/>`),
    P("grille", (p) =>
      [0, 1, 2, 3].map((i) => `<rect x="${47 + i * 9}" y="76" width="5" height="9" rx="1.5" fill="${p.accent}"/>`).join("")),
    P("smile", (p) => `<path d="M50 76 Q64 87 78 76" fill="none" stroke="${p.accent}" stroke-width="5" stroke-linecap="round"/>`),
    P("speaker", (p) =>
      `<rect x="46" y="75" width="36" height="11" rx="5.5" fill="${p.face}"/>` +
      [0, 1, 2].map((i) => `<circle cx="${55 + i * 9}" cy="80.5" r="2.2" fill="${p.accent}"/>`).join("")),
    P("none", () => ""),
  ];

  // Order matters: axis i reads hash byte i. Must match AXES in the Python.
  const SLOTS = {
    body: BODIES, antenna: ANTENNAE, ears: EARS, head: HEADS,
    detail: DETAILS, face: FACES, eyes: EYES, mouth: MOUTHS,
  };
  const AXES = { base: BASES, highlight: HIGHLIGHTS, tint: TINTS, ...SLOTS };

  const options = (axis) => AXES[axis].map((p) => p.name);
  const idx = (axis, name) => options(axis).indexOf(name);

  // ---- selection --------------------------------------------------------------
  const TE = new TextEncoder();

  function digest(seed, version) {
    return sha256(TE.encode(`${version || VERSION}:${String(seed).trim().toLowerCase()}`));
  }

  function weighted(byte, parts) {
    let r = byte % parts.reduce((s, p) => s + p.weight, 0);
    for (let i = 0; i < parts.length; i++) {
      r -= parts[i].weight;
      if (r < 0) return i;
    }
    throw new Error("unreachable");
  }

  function describe(c) {
    const out = {};
    for (const axis of Object.keys(AXES)) out[axis] = AXES[axis][c[axis]].name;
    return out;
  }

  function applyRules(c) {
    const n = describe(c);
    if (n.eyes === "happy" && n.mouth === "none") c.mouth = idx("mouth", "smile");
    if (n.eyes === "cyclops" && n.mouth === "speaker") c.mouth = idx("mouth", "line");
    if ((n.head === "tall" || n.head === "dome") && n.antenna === "dish") c.antenna = idx("antenna", "ball");
    if (n.face === "band" && n.detail === "top-stripe") c.detail = idx("detail", "none");
    if (n.face === "band" && n.detail === "side-plates") c.detail = idx("detail", "none");
    return c;
  }

  function choicesFor(seed, version) {
    const h = digest(seed, version);
    const c = {};
    Object.keys(AXES).forEach((axis, i) => {
      c[axis] = weighted(h[i], AXES[axis]);
    });
    return applyRules(c);
  }

  // ---- rendering --------------------------------------------------------------
  function render(c, size, background = true) {
    const p = buildPalette(BASES[c.base], HIGHLIGHTS[c.highlight], TINTS[c.tint]);
    const head = HEADS[c.head];
    const face = FACES[c.face];
    const hm = head.meta;
    const cid = `tah-${head.name}`;
    const clip = `<clipPath id="${cid}">${head.value("#000")}</clipPath>`;

    const eyeP = { ...p, eye: p[face.meta.eye], pupil: p[face.meta.pupil] };
    const shadow = `<rect x="0" y="${hm.bottom - 11}" width="128" height="11" fill="${p.shade}"/>`;
    let faceSvg = face.value(p);
    let clipped = DETAILS[c.detail].value(p, hm) + shadow;
    if (face.meta.clip) {
      clipped += faceSvg;
      faceSvg = "";
    }

    const svg = [
      `<defs>${clip}</defs>`,
      background ? `<rect width="${SIZE}" height="${SIZE}" fill="${p.bg}"/>` : "",
      BODIES[c.body].value(p),
      ANTENNAE[c.antenna].value(p),
      EARS[c.ears].value(p),
      head.value(p.body),
      `<g clip-path="url(#${cid})">${clipped}</g>`,
      faceSvg,
      EYES[c.eyes].value(eyeP),
      MOUTHS[c.mouth].value(p),
    ];
    const dims = size ? ` width="${size}" height="${size}"` : "";
    return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${SIZE} ${SIZE}"${dims}>` + svg.join("") + "</svg>";
  }

  const avatar = (seed, size, version) => render(choicesFor(seed, version), size);

  // A ready-to-insert element. Marked decorative: the surrounding text already
  // names the beam, and the picture adds nothing for a screen reader.
  function avatarElement(seed, size) {
    const span = document.createElement("span");
    span.className = "beamsig-avatar";
    span.setAttribute("aria-hidden", "true");
    span.innerHTML = avatar(seed, size);
    return span;
  }

  ns.avatar = { VERSION, avatar, avatarElement, choicesFor, describe, options, render, sha256 };
})(typeof globalThis !== "undefined" ? globalThis : self);
