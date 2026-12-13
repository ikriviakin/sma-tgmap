"use strict";

const KINDS = {
  copy:    { label: "Копипаста без источника", color: "#e0484f" },
  forward: { label: "Репосты",                 color: "#3b6fd8" },
  link:    { label: "Ссылки t.me",             color: "#9aa3b2" },
  mention: { label: "@упоминания",             color: "#b9c0cc" },
};
const KIND_ORDER = ["copy", "forward", "link", "mention"];

// Цвета сообществ: 0 — самое большое.
const PALETTE = ["#4e79a7", "#f28e2b", "#59a14f", "#b07aa1", "#edc948", "#76b7b2",
                 "#ff9da7", "#9c755f", "#e15759", "#86bcb6", "#8cd17d", "#d4a6c8"];
const communityColor = (c) => (c >= 0 && c < PALETTE.length ? PALETTE[c] : "#b8bec9");
const DIM = "#e4e7ec";

const state = {
  nodes: new Map(),        // id -> node из API
  edges: [],               // все рёбра из API
  enabled: new Set(KIND_ORDER),
  selected: null,
  hovered: null,
  copiesDir: "in",
};

const $ = (sel) => document.querySelector(sel);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) =>
  ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const fmt = (n) => Number(n).toLocaleString("ru-RU");
const fmtCompact = (n) => n >= 1e6 ? (n / 1e6).toFixed(1).replace(".0", "") + " млн"
  : n >= 1e3 ? Math.round(n / 1e3) + " тыс" : String(n);

const graph = new graphology.DirectedGraph();
let renderer;

async function api(path) {
  const r = await fetch(path);
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r.json();
}

// ---------- загрузка ----------

async function init() {
  const [stats, data] = await Promise.all([api("/api/stats"), api("/api/graph")]);
  renderStats(stats);

  for (const n of data.nodes) {
    state.nodes.set(n.id, n);
    graph.addNode(n.id, {
      x: n.x, y: n.y,
      size: 3 + Math.sqrt(n.pagerank) * 55,
      color: communityColor(n.community),
      label: n.label,
    });
  }
  state.edges = data.edges;

  renderer = new Sigma(graph, $("#graph"), {
    defaultEdgeType: "arrow",
    labelRenderedSizeThreshold: 9,
    labelFont: "system-ui, sans-serif",
    labelSize: 12,
    zIndex: true,
    nodeReducer,
    edgeReducer,
  });

  renderer.on("clickNode", ({ node }) => select(node));
  renderer.on("clickStage", () => select(null));
  renderer.on("enterNode", ({ node, event }) => { state.hovered = node; showTooltip(node, event); renderer.refresh(); });
  renderer.on("leaveNode", () => { state.hovered = null; $("#tooltip").hidden = true; renderer.refresh(); });

  renderFilters();
  rebuildEdges();
  renderTopList();
  setupSearch();

  const fromHash = decodeURIComponent(location.hash.slice(1));
  if (fromHash && graph.hasNode(fromHash)) select(fromHash);
}

function renderStats(s) {
  $("#stats").innerHTML = [
    ["Каналов", fmt(s.channels)],
    ["Постов", fmt(s.posts)],
    ["Связей", fmt(s.edges)],
    ["Сообществ", fmt(s.communities)],
  ].map(([l, v]) => `<div class="stat"><b>${v}</b><span>${l}</span></div>`).join("") +
    `<div class="stat copy"><b>${fmt(s.copies_uncredited)}</b><span>копий без источника из ${fmt(s.copies)}</span></div>`;
}

// ---------- рёбра и фильтры ----------

function rebuildEdges() {
  graph.clearEdges();
  const pairs = new Map();
  for (const e of state.edges) {
    if (!state.enabled.has(e.kind) || !graph.hasNode(e.src) || !graph.hasNode(e.dst)) continue;
    const key = e.src + ">" + e.dst;
    const p = pairs.get(key) || { src: e.src, dst: e.dst, total: 0, kinds: {} };
    p.total += e.weight;
    p.kinds[e.kind] = (p.kinds[e.kind] || 0) + e.weight;
    pairs.set(key, p);
  }
  for (const p of pairs.values()) {
    const main = KIND_ORDER.find((k) => p.kinds[k]); // копипаста важнее всего
    graph.addDirectedEdge(p.src, p.dst, {
      size: 0.6 + Math.log2(1 + p.total) * 0.7,
      color: KINDS[main].color,
      kind: main,
      weight: p.total,
    });
  }
  renderer.refresh();
}

function renderFilters() {
  const counts = {};
  for (const e of state.edges) counts[e.kind] = (counts[e.kind] || 0) + e.weight;
  $("#kind-filters").innerHTML = KIND_ORDER.map((k) => `
    <label><input type="checkbox" data-kind="${k}" ${state.enabled.has(k) ? "checked" : ""}>
      <span class="swatch" style="background:${KINDS[k].color}"></span>${KINDS[k].label}
      <span class="count">${fmt(counts[k] || 0)}</span></label>`).join("");
  $("#kind-filters").addEventListener("change", (ev) => {
    const k = ev.target.dataset.kind;
    ev.target.checked ? state.enabled.add(k) : state.enabled.delete(k);
    rebuildEdges();
  });
}

// ---------- подсветка ----------

function focusSet() {
  const center = state.hovered || state.selected;
  if (!center) return null;
  return new Set([center, ...graph.neighbors(center)]);
}

function nodeReducer(node, data) {
  const focus = focusSet();
  if (!focus) return data;
  if (focus.has(node)) {
    return { ...data, zIndex: 1, highlighted: node === state.selected, forceLabel: true };
  }
  return { ...data, color: DIM, label: "", zIndex: 0 };
}

function edgeReducer(edge, data) {
  const center = state.hovered || state.selected;
  if (!center) return data;
  const [s, t] = graph.extremities(edge);
  if (s === center || t === center) return { ...data, size: data.size + 0.8, zIndex: 1 };
  return { ...data, hidden: true };
}

function showTooltip(node, event) {
  const n = state.nodes.get(node);
  const tip = $("#tooltip");
  tip.innerHTML = `<b>${esc(n.label)}</b><br>${n.username ? "@" + esc(n.username) + " · " : ""}${fmtCompact(n.participants)} подписчиков`;
  const rect = $("#graph").getBoundingClientRect();
  const pos = renderer.graphToViewport(graph.getNodeAttributes(node));
  tip.style.left = Math.min(pos.x + 14, rect.width - 270) + "px";
  tip.style.top = pos.y + 14 + "px";
  tip.hidden = false;
}

// ---------- выбор канала ----------

async function select(id) {
  state.selected = id;
  renderer.refresh();
  history.replaceState(null, "", id ? "#" + id : location.pathname);
  if (!id) {
    $("#panel-empty").hidden = false;
    $("#panel-content").hidden = true;
    return;
  }
  const pos = renderer.getNodeDisplayData(id);
  if (pos) renderer.getCamera().animate({ x: pos.x, y: pos.y, ratio: 0.45 }, { duration: 500 });

  $("#panel-empty").hidden = true;
  const box = $("#panel-content");
  box.hidden = false;
  box.innerHTML = `<p class="none">Загрузка…</p>`;
  try {
    const c = await api(`/api/channels/${id}`);
    if (state.selected !== id) return;
    box.innerHTML = renderChannel(c);
    bindChannelPanel(box, c);
    loadCopies(c.id);
  } catch (err) {
    box.innerHTML = `<p class="none">Ошибка: ${esc(err.message)}</p>`;
  }
}

function renderChannel(c) {
  const own = c.posts - c.forwards - c.copied;
  const pct = (n) => (c.posts ? (100 * n / c.posts) : 0);
  const pr = c.pagerank != null ? (c.pagerank * 100).toFixed(2) : "—";
  const color = communityColor(c.community ?? -1);

  return `
    <div class="ch-head">
      <span class="ch-dot" style="background:${color}"></span>
      <div>
        <h2 class="ch-title">${esc(c.title)}</h2>
        <div class="ch-user">${c.username ? `<a href="https://t.me/${esc(c.username)}" target="_blank" rel="noopener">@${esc(c.username)}</a> · ` : ""}${fmt(c.participants)} подписчиков</div>
        <div class="badges">
          ${c.seed ? `<span class="badge">стартовый канал</span>` : ""}
          ${c.community != null ? `<span class="badge">сообщество ${c.community + 1}</span>` : ""}
          ${roleBadge(c)}
        </div>
      </div>
    </div>
    ${c.about ? `<p class="ch-about">${esc(c.about)}</p>` : ""}

    <div class="grid">
      <div class="cell"><b>${fmt(c.posts)}</b><span>постов за период</span></div>
      <div class="cell"><b>${pr}</b><span>PageRank, %</span></div>
      <div class="cell"><b>${fmt(c.copied_from)}</b><span>раз скопировали его</span></div>
      <div class="cell"><b>${fmt(c.forwards)}</b><span>репостов</span></div>
      <div class="cell copy"><b>${fmt(c.copied_uncredited)}</b><span>копий без источника</span></div>
      <div class="cell"><b>${fmt(c.copied - c.copied_uncredited)}</b><span>копий с источником</span></div>
    </div>

    <div class="orig">
      <h3>Из чего состоит лента</h3>
      <div class="orig-bar">
        <div style="width:${pct(own)}%;background:var(--ok)"></div>
        <div style="width:${pct(c.forwards)}%;background:var(--forward)"></div>
        <div style="width:${pct(c.copied - c.copied_uncredited)}%;background:#f2a35e"></div>
        <div style="width:${pct(c.copied_uncredited)}%;background:var(--copy)"></div>
      </div>
      <div class="orig-legend">
        <span><i style="background:var(--ok)"></i>своё ${pct(own).toFixed(1)}%</span>
        <span><i style="background:var(--forward)"></i>репосты ${pct(c.forwards).toFixed(1)}%</span>
        <span><i style="background:#f2a35e"></i>копии с источником ${pct(c.copied - c.copied_uncredited).toFixed(1)}%</span>
        <span><i style="background:var(--copy)"></i>без источника ${pct(c.copied_uncredited).toFixed(1)}%</span>
      </div>
    </div>

    <h3>У кого берёт</h3>
    ${renderNeighbors(c.sources)}
    <h3>Кто берёт у него</h3>
    ${renderNeighbors(c.consumers)}

    <div class="tabs">
      <button class="tab ${state.copiesDir === "in" ? "active" : ""}" data-dir="in">Что он скопировал</button>
      <button class="tab ${state.copiesDir === "out" ? "active" : ""}" data-dir="out">Что скопировали у него</button>
    </div>
    <div id="copies"><p class="none">Загрузка…</p></div>`;
}

function roleBadge(c) {
  const takes = c.sources.reduce((s, n) => s + n.total, 0);
  const gives = c.consumers.reduce((s, n) => s + n.total, 0);
  if (gives + takes < 5) return "";
  if (gives > takes * 2) return `<span class="badge">первоисточник</span>`;
  if (takes > gives * 2) return `<span class="badge">агрегатор</span>`;
  return `<span class="badge">ретранслятор</span>`;
}

function renderNeighbors(list) {
  if (!list.length) return `<p class="none">Нет связей</p>`;
  return `<table class="nb">${list.map((n) => {
    const bar = KIND_ORDER.filter((k) => n[k]).map((k) =>
      `<div style="flex:${n[k]};background:${KINDS[k].color}" title="${KINDS[k].label}: ${n[k]}"></div>`).join("");
    const onMap = graph.hasNode(n.id);
    return `<tr class="${onMap ? "clickable" : ""}" data-id="${n.id}">
      <td>${esc(n.title)}${onMap ? "" : ` <span class="muted">(не обойдён)</span>`}</td>
      <td><div class="kinds">${bar}</div></td>
      <td class="num">${fmt(n.total)}</td></tr>`;
  }).join("")}</table>`;
}

function bindChannelPanel(box, c) {
  box.querySelectorAll("tr.clickable").forEach((tr) => tr.addEventListener("click", () => select(tr.dataset.id)));
  box.querySelectorAll(".tab").forEach((b) => b.addEventListener("click", () => {
    state.copiesDir = b.dataset.dir;
    box.querySelectorAll(".tab").forEach((x) => x.classList.toggle("active", x === b));
    loadCopies(c.id);
  }));
}

async function loadCopies(id) {
  const el = $("#copies");
  if (!el) return;
  const list = await api(`/api/channels/${id}/copies?dir=${state.copiesDir}`);
  if (state.selected !== id) return;
  if (!list.length) {
    el.innerHTML = `<p class="none">${state.copiesDir === "in" ? "Копий чужих постов не найдено." : "Никто не копировал его посты."}</p>`;
    return;
  }
  el.innerHTML = list.map(renderCopy).join("");
}

function lagText(sec) {
  if (sec < 3600) return `через ${Math.max(1, Math.round(sec / 60))} мин`;
  if (sec < 86400) return `через ${(sec / 3600).toFixed(1).replace(".0", "")} ч`;
  return `через ${(sec / 86400).toFixed(1).replace(".0", "")} дн`;
}

function postLink(p) {
  const name = esc(p.title || p.username);
  const when = new Date(p.date).toLocaleString("ru-RU", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const link = p.username ? `<a href="https://t.me/${esc(p.username)}/${p.post_id}" target="_blank" rel="noopener">${name}</a>` : name;
  return `${link} · ${when}`;
}

function renderCopy(p) {
  return `<div class="copy-card">
    <div class="copy-meta">
      <span class="sim">${Math.round(p.similarity * 100)}% совпадение</span>
      <span>${lagText(p.lag_seconds)}</span>
      <span class="cred ${p.credited ? "yes" : "no"}">${p.credited ? "источник указан" : "без источника"}</span>
    </div>
    <div class="copy-post"><div class="who">Оригинал · ${postLink(p.src)}</div><div class="txt">${esc(p.src.text)}</div></div>
    <div class="copy-post"><div class="who">Копия · ${postLink(p.dst)}</div><div class="txt">${esc(p.dst.text)}</div></div>
  </div>`;
}

// ---------- список и поиск ----------

function renderTopList() {
  const top = [...state.nodes.values()].sort((a, b) => b.pagerank - a.pagerank).slice(0, 12);
  $("#top-list").innerHTML = top.map((n) =>
    `<li data-id="${n.id}">${esc(n.label)} <span style="color:var(--muted)">${(n.pagerank * 100).toFixed(1)}</span></li>`).join("");
  $("#top-list").addEventListener("click", (e) => {
    const li = e.target.closest("li");
    if (li) select(li.dataset.id);
  });
}

function setupSearch() {
  const byText = new Map();
  const opts = [];
  for (const n of state.nodes.values()) {
    const text = n.username ? `${n.label} (@${n.username})` : n.label;
    byText.set(text.toLowerCase(), n.id);
    if (n.username) byText.set(n.username.toLowerCase(), n.id);
    opts.push(`<option value="${esc(text)}">`);
  }
  $("#channel-list").innerHTML = opts.join("");
  $("#search").addEventListener("change", (e) => {
    const q = e.target.value.trim().toLowerCase().replace(/^@/, "");
    const id = byText.get(q) || [...byText.entries()].find(([t]) => t.includes(q))?.[1];
    if (id) select(id);
  });
}

init().catch((err) => {
  $("#graph").innerHTML = `<p style="padding:20px;color:var(--copy)">Не удалось загрузить данные: ${esc(err.message)}</p>`;
  console.error(err);
});
