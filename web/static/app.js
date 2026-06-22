// app.js — progressive enhancement for UpDog.
//
// Without JavaScript the form posts to /check and the server renders the
// dashboard. With JavaScript we intercept the submit, call the JSON API at
// /api/check, and render the results in place without a full page reload.
(() => {
  "use strict";

  const form = document.getElementById("check-form");
  if (!form) return;

  const textarea = document.getElementById("urls");
  const btn = document.getElementById("check-btn");
  const results = document.getElementById("results");
  const summary = document.getElementById("summary");
  const empty = document.getElementById("empty");
  const note = document.getElementById("form-note");

  const esc = (s) =>
    String(s).replace(/[&<>"']/g, (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])
    );

  function setLoading(on) {
    btn.classList.toggle("loading", on);
    btn.disabled = on;
  }

  function summaryHTML(items) {
    const up = items.filter((r) => r.up).length;
    const down = items.length - up;
    return (
      `<div class="stat"><span class="stat-num">${items.length}</span><span class="stat-label">checked</span></div>` +
      `<div class="stat up"><span class="stat-num">${up}</span><span class="stat-label">up</span></div>` +
      `<div class="stat down"><span class="stat-num">${down}</span><span class="stat-label">down</span></div>`
    );
  }

  function cardHTML(r, maxLatency) {
    const cls = r.up ? "up" : "down";
    const code = r.statusCode ? r.statusCode : "—";
    const pct = maxLatency > 0 ? Math.max(4, Math.round((r.latencyMs / maxLatency) * 100)) : 0;
    const err = r.error ? `<p class="card-error">${esc(r.error)}</p>` : "";
    return (
      `<article class="card ${cls}">` +
        `<div class="card-status"><span class="pill ${cls}">${r.up ? "UP" : "DOWN"}</span></div>` +
        `<div class="card-main">` +
          `<p class="card-url" title="${esc(r.url)}">${esc(r.url)}</p>` +
          err +
          `<div class="latency-bar"><span style="width:${pct}%"></span></div>` +
        `</div>` +
        `<div class="card-meta">` +
          `<span class="meta-code">${code}</span>` +
          `<span class="meta-latency">${r.latencyMs}<span class="unit">ms</span></span>` +
        `</div>` +
      `</article>`
    );
  }

  function rejectedHTML(rejected) {
    if (!rejected || !rejected.length) return "";
    const items = rejected
      .map((x) => `<li><code>${esc(x.line)}</code> — ${esc(x.reason)}</li>`)
      .join("");
    return `<div class="rejected"><p class="rejected-title">Skipped ${rejected.length} line(s):</p><ul>${items}</ul></div>`;
  }

  function render(data) {
    const items = data.results || [];
    const maxLatency = items.reduce((m, r) => Math.max(m, r.latencyMs || 0), 0);
    summary.innerHTML = summaryHTML(items);
    summary.hidden = items.length === 0;
    results.innerHTML = rejectedHTML(data.rejected) + items.map((r) => cardHTML(r, maxLatency)).join("");
    if (empty) empty.hidden = items.length > 0 || (data.rejected && data.rejected.length > 0);
  }

  async function check() {
    const urls = textarea.value.split("\n").map((s) => s.trim()).filter(Boolean);
    if (!urls.length) {
      textarea.focus();
      return;
    }
    setLoading(true);
    if (note) note.textContent = `Checking ${urls.length} site${urls.length === 1 ? "" : "s"}…`;
    const started = performance.now();
    try {
      const resp = await fetch("/api/check", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ urls }),
      });
      if (!resp.ok) throw new Error("HTTP " + resp.status);
      const data = await resp.json();
      render(data);
      const ms = Math.round(performance.now() - started);
      const n = (data.results || []).length;
      if (note) note.textContent = `Checked ${n} site${n === 1 ? "" : "s"} in ${ms} ms.`;
    } catch (e) {
      if (note) note.textContent = "Something went wrong: " + e.message;
    } finally {
      setLoading(false);
    }
  }

  form.addEventListener("submit", (e) => {
    e.preventDefault();
    check();
  });
})();
