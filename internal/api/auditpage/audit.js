// The audit page reads GET /v1/audit with the admin token typed in. Every
// value is shown as text, never as HTML: summaries hold what agents ran.
(function () {
  "use strict";
  var $ = function (id) { return document.getElementById(id); };
  // Refusals and limits: an action the engine stopped, not one that failed.
  var refusals = { secret_refused: true, limit: true, quota: true };
  try { $("token").value = sessionStorage.getItem("cairn-audit-token") || ""; } catch (e) {}

  function cell(row, text, cls) {
    var td = document.createElement("td");
    td.textContent = text || "";
    if (cls) td.className = cls;
    row.appendChild(td);
  }

  function show(events, badOnly) {
    var body = $("rows");
    body.textContent = "";
    var shown = 0, bad = 0;
    events.forEach(function (ev) {
      var isBad = !!ev.error || refusals[ev.kind] === true;
      if (isBad) bad++;
      if (badOnly && !isBad) return;
      var tr = document.createElement("tr");
      if (isBad) tr.className = "bad";
      cell(tr, new Date(ev.time).toLocaleString(), "t");
      cell(tr, ev.key || "-", "mono");
      cell(tr, ev.workspace_id || "-", "mono");
      cell(tr, ev.kind, "k");
      cell(tr, ev.summary);
      cell(tr, ev.error, "e");
      body.appendChild(tr);
      shown++;
    });
    return { shown: shown, bad: bad };
  }

  async function load() {
    var token = $("token").value.trim();
    try { sessionStorage.setItem("cairn-audit-token", token); } catch (e) {}
    var q = new URLSearchParams({ limit: "1000" });
    ["since", "workspace", "kind"].forEach(function (k) { var v = $(k).value.trim(); if (v) q.set(k, v); });
    var key = $("key").value.trim();
    if (key) q.set("key", key);
    $("status").textContent = "Loading…";
    var all = [], after = 0;
    try {
      for (var page = 0; page < 20; page++) {
        if (after) q.set("after", String(after));
        var res = await fetch("v1/audit?" + q.toString(), { headers: { Authorization: "Bearer " + token }, cache: "no-store" });
        var body = await res.json().catch(function () { return {}; });
        if (!res.ok) {
          var msg = (body.error && (body.error.message || body.error)) || res.statusText;
          $("status").textContent = res.status === 401 || res.status === 403 ? "Not allowed: the audit needs an admin key." : "Error: " + msg;
          $("rows").textContent = "";
          return;
        }
        var evs = body.events || [];
        all = all.concat(evs);
        if (evs.length < 1000) break;
        after = evs[evs.length - 1].id;
      }
      var r = show(all, $("bad").checked);
      $("status").textContent = all.length + " actions" + (all.length >= 20000 ? " (the first 20,000; narrow the filters)" : "") +
        ", " + r.bad + " refused or failed" + (r.shown !== all.length ? "; showing " + r.shown : "") + ".";
    } catch (e) {
      $("status").textContent = "Could not reach the engine: " + e.message;
    }
  }

  $("f").addEventListener("submit", function (e) { e.preventDefault(); load(); });
  $("bad").addEventListener("change", function () { if ($("rows").children.length || $("status").textContent) load(); });
})();
