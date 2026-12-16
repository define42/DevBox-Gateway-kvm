"use strict";

// Run with: node --test internal/gateway/dashboard.test.cjs
const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const path = require("node:path");
const { createPerformancePanel, guestPasswordsMatch, clearGuestPassword } = require("./dashboard.js");

test("DevBox passwords must match exactly and can be corrected before submission", () => {
  const errors = [];
  const confirmation = {
    value: "my new passphrase",
    setCustomValidity(message) { this.message = message; },
    reportValidity() { errors.push(this.message); },
  };
  const form = { elements: {
    name: { value: "workstation" }, image: { value: "chosen-image" },
    guest_password: { value: "my new passphrase " }, guest_password_confirm: confirmation,
  } };
  assert.equal(guestPasswordsMatch(form), false);
  assert.deepEqual(errors, ["DevBox passwords must match."]);
  assert.equal(confirmation.message, "");
  confirmation.value = form.elements.guest_password.value;
  assert.equal(guestPasswordsMatch(form), true);

  clearGuestPassword(form);
  assert.equal(form.elements.guest_password.value, "");
  assert.equal(confirmation.value, "");
  assert.equal(form.elements.name.value, "workstation");
  assert.equal(form.elements.image.value, "chosen-image");
});

test("both creation forms require a separate guest password and confirmation", () => {
  const html = readFileSync(path.join(__dirname, "dashboard.html"), "utf8");
  const fields = html.match(/{{define "guest-password-fields"}}([\s\S]*?){{end}}/)[1];
  for (const name of ["guest_password", "guest_password_confirm"]) {
    const input = fields.match(new RegExp('<input[^>]*name="' + name + '"[^>]*>'))[0];
    assert.match(input, /type="password"/);
    assert.match(input, /autocomplete="new-password"/);
    assert.match(input, /minlength="12"/);
    assert.match(input, /required/);
    assert.doesNotMatch(input, /value=/);
  }
  assert.match(fields, /initial password for Remote Desktop and Linux/);
  assert.match(html, /<noscript>[\s\S]*{{template "guest-password-fields" "fallback"}}[\s\S]*<\/noscript>/);
  assert.match(html, /id="create-form"[\s\S]*{{template "guest-password-fields" "vm"}}/);
});

function fixture() {
  const nodes = Object.fromEntries([
    "subtitle", "status", "message", "sampled-at", "metrics", "cpu", "resident", "guest-memory",
    "connections", "encoder", "frames", "fps", "encode", "write", "ack",
    "rdp-download", "rdp-upload", "data-sent", "data-received",
    "vcpu-note", "vcpu-tables", "vcpu-rows", "vcpu-details", "vcpu-memory",
    "wheel-note", "wheel-stats", "wheel-rows",
    "memory-stats", "memory-table", "memory-note", "mapped", "huge-page-share",
    "pages-4k", "pages-2m", "pages-1g", "host-minor", "host-major", "kvm-faults", "kvm-fixed", "tlb-flushes",
  ].map((name) => [name, {
    textContent: "", className: "", attributes: {},
    setAttribute(key, value) { this.attributes[key] = value; },
  }]));
  for (const name of ["vcpu-rows", "vcpu-details", "vcpu-memory", "wheel-rows"]) {
    Object.assign(nodes[name], {
      rows: [],
      ownerDocument: { createElement: (tag) => ({ tag }) },
      replaceChildren() { this.rows = []; },
      insertRow() {
        const row = { cells: [], append(cell) { this.cells.push(cell); }, insertCell() { this.cells.push({}); } };
        this.rows.push(row);
        return row;
      },
    });
  }
  const requests = [];
  const timers = new Map();
  let visible = true;
  let nextTimer = 0;
  let expired = false;
  const panel = createPerformancePanel({
    nodes,
    fetchSample(url, options) {
      return new Promise((resolve, reject) => requests.push({ url, options, resolve, reject }));
    },
    isVisible: () => visible,
    sessionExpired: (response) => { expired = response.status === 401; return expired; },
    schedule(callback, delay) { const id = ++nextTimer; timers.set(id, { callback, delay }); return id; },
    unschedule(id) { timers.delete(id); },
  });
  return {
    panel, nodes, requests, timers, expired: () => expired,
    visible(value) { visible = value; panel.visibilityChanged(); },
    tick() { const [id, timer] = timers.entries().next().value; timers.delete(id); timer.callback(); },
  };
}

function row(id = "vm-one", state = "running") { return { vmId: id, vmName: "Office " + id, vmState: state }; }

function sample(overrides = {}) {
  return {
    state: "live", sampledAt: "2026-10-18T12:00:00Z", cpuPercent: 185.5,
    residentBytes: 2 * 1024 ** 3, guestMemoryBytes: 4 * 1024 ** 3, connections: 1,
    encoder: "software", framesSent: 420, framesPerSecond: 30, encodeMs: 4.5, writeMs: 1.2, ackMs: 8,
    network: { sentBytes: 3 * 1024 ** 3, receivedBytes: 128 * 1024, sentMbps: 12.345, receivedMbps: 0.008 },
    ...overrides,
  };
}

function reply(request, data = sample(), status = 200) {
  request.resolve({ ok: status === 200, status, json: async () => data });
}

async function settled() { await new Promise((resolve) => setImmediate(resolve)); }

test("performance is opt-in, encodes only the selected VM, and distinguishes zero from null", async () => {
  const f = fixture();
  assert.equal(f.requests.length, 0);
  f.panel.open(row("vm/one"));
  assert.equal(f.requests[0].url, "/vms/vm%2Fone/performance");
  assert.equal(f.requests[0].options.cache, "no-store");
  assert.equal(f.requests[0].options.credentials, "same-origin");
  reply(f.requests[0], sample({ cpuPercent: 185.5, framesPerSecond: 0, encodeMs: null, ackMs: 0 }));
  await settled();
  assert.equal(f.nodes.status.textContent, "Live");
  assert.match(f.nodes.cpu.textContent, /185/);
  assert.equal(f.nodes.fps.textContent, "0");
  assert.equal(f.nodes.encode.textContent, "Not sampled");
  assert.equal(f.nodes.ack.textContent, "0 ms");
  assert.equal(f.nodes.resident.textContent, "2 GiB");
  assert.equal(f.nodes["guest-memory"].textContent, "4 GiB");
  assert.equal(f.timers.size, 1);
  assert.equal([...f.timers.values()][0].delay, 5000);
  f.panel.close();
});

test("vCPU rates distinguish CPU time, KVM exits and returns, preserving zero and missing counters", async () => {
  const f = fixture();
  const rows = f.nodes["vcpu-rows"];
  const details = f.nodes["vcpu-details"];
  const cpu = {
    id: 0, cpuPercent: 81.5, exitsPerSecond: 5132, userspaceReturnsPerSecond: 0.02,
    irqInjectionsPerSecond: 1200, haltExitsPerSecond: 36.2, haltPollMsPerSecond: 3,
    ioExitsPerSecond: 0, mmioExitsPerSecond: 1, irqExitsPerSecond: 22,
    haltPollSuccessPercent: 31, haltPollFailMsPerSecond: 2, haltWaitMsPerSecond: 145,
  };
  f.panel.open(row());
  reply(f.requests[0], sample({ vcpus: 2, vcpuStats: [cpu, { id: 1, cpuPercent: 0, exitsPerSecond: null }] }));
  await settled();
  assert.equal(f.nodes["vcpu-tables"].hidden, false);
  assert.equal(f.nodes["vcpu-note"].hidden, true);
  assert.equal(rows.rows.length, 2);
  assert.equal(rows.rows[0].cells[0].scope, "row");
  assert.deepEqual(rows.rows[0].cells.map(c => c.textContent), ["0", "81.5%", "5,132", "<0.1", "1,200", "36.2", "3"]);
  assert.deepEqual(details.rows[0].cells.map(c => c.textContent), ["0", "0", "1", "22", "31%", "2", "145"]);
  assert.deepEqual(rows.rows[1].cells.map(c => c.textContent), ["1", "0%", "—", "—", "—", "—", "—"]);
  f.tick();
  reply(f.requests[1], sample({ vcpus: 2, vcpuStats: [{ id: 0 }, { id: 1, userspaceReturnsPerSecond: 0 }] }));
  await settled();
  assert.equal(rows.rows[0].cells[1].textContent, "—");
  assert.equal(rows.rows[1].cells[3].textContent, "0");
  assert.equal(details.rows[0].cells[4].textContent, "—");
  f.panel.close();
  assert.equal(rows.rows.length, 0);
  assert.equal(details.rows.length, 0);
});

test("unavailable vCPU statistics and stale samples clear the per-CPU tables", async () => {
  for (const overrides of [{}, { vcpuStats: null }, { state: "stale", vcpuStats: [{ id: 0, cpuPercent: 75 }] }]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ vcpuStats: Array.from({ length: 64 }, (_, id) => ({ id, cpuPercent: id })) }));
    await settled();
    assert.equal(f.nodes["vcpu-rows"].rows.length, 64);
    f.tick();
    reply(f.requests[1], sample(overrides));
    await settled();
    assert.equal(f.nodes["vcpu-tables"].hidden, true);
    assert.equal(f.nodes["vcpu-rows"].rows.length, 0);
    assert.equal(f.nodes["vcpu-details"].rows.length, 0);
    assert.equal(f.nodes["vcpu-note"].textContent, "Unavailable");
    assert.equal(f.nodes.cpu.textContent, overrides.state === "stale" ? "Unavailable" : "185.5%");
    f.panel.close();
  }
});

test("vCPU tables reject invalid, duplicate, mismatched and oversized rows", async () => {
  for (const overrides of [
    { vcpuStats: {} }, { vcpuStats: [] }, { vcpuStats: [null] },
    { vcpuStats: [{ id: "0" }] }, { vcpuStats: [{ id: 1 }] }, { vcpuStats: [{ id: 0 }, { id: 0 }] },
    { vcpus: 2, vcpuStats: [{ id: 0 }] },
    { vcpuStats: [{ id: 0, haltPollSuccessPercent: 101 }] }, { vcpuStats: [{ id: 0, exitsPerSecond: "<img>" }] },
    { vcpuStats: [{ id: 0, cpuPercent: Infinity }] }, { vcpuStats: [{ id: 0, irqExitsPerSecond: -1 }] },
    { vcpuStats: [{ id: 0, kvmFaultsPerSecond: -1 }] }, { vcpuStats: [{ id: 0, tlbFlushesPerSecond: "123" }] },
    { vcpuStats: Array.from({ length: 65 }, (_, id) => ({ id })) },
  ]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample(overrides));
    await settled();
    assert.equal(f.nodes.status.textContent, "Unavailable");
    assert.equal(f.nodes["vcpu-rows"].rows.length, 0);
    assert.equal(f.timers.size, 1);
    f.panel.close();
  }
});

test("memory shows page counts, mapped bytes, worker fault rates and KVM activity by vCPU", async () => {
  const f = fixture();
  const n = f.nodes;
  const memoryStats = {
    pages4K: 65536, pages2M: 384, pages1G: 1, mappedBytes: 2 * 1024 ** 3, hugePagePercent: 87.5,
    minorFaultsPerSecond: 4.2, majorFaultsPerSecond: 0.02,
    kvmFaultsPerSecond: 16, kvmFixedFaultsPerSecond: 15, tlbFlushesPerSecond: 3,
  };
  const vcpuStats = [
    { id: 0, kvmFaultsPerSecond: 11.5, kvmFixedFaultsPerSecond: 11, tlbFlushesPerSecond: 3 },
    { id: 1, kvmFaultsPerSecond: 4.5, kvmFixedFaultsPerSecond: 4, tlbFlushesPerSecond: 0 },
  ];
  f.panel.open(row());
  reply(f.requests[0], sample({ memoryStats, vcpuStats }));
  await settled();
  assert.equal(n["memory-stats"].hidden, false);
  assert.equal(n["memory-table"].hidden, false);
  assert.equal(n["memory-note"].hidden, true);
  for (const [field, expected] of Object.entries({
    mapped: "2 GiB", "huge-page-share": "87.5%", "pages-4k": "65,536", "pages-2m": "384", "pages-1g": "1",
    "host-minor": "4.2", "host-major": "<0.1", "kvm-faults": "16", "kvm-fixed": "15", "tlb-flushes": "3",
  })) assert.equal(n[field].textContent, expected, field);
  const rows = () => n["vcpu-memory"].rows.map(r => r.cells.map(cell => cell.textContent));
  assert.deepEqual(rows(), [["0", "11.5", "11", "3"], ["1", "4.5", "4", "0"]]);
  f.tick();
  reply(f.requests[1], sample({
    memoryStats: { mappedBytes: 4096, hugePagePercent: 0, pages2M: 0, pages1G: null, majorFaultsPerSecond: 0 },
    vcpuStats: [{ id: 0, kvmFaultsPerSecond: null, tlbFlushesPerSecond: 0 }],
  }));
  await settled();
  assert.equal(n.mapped.textContent, "4 KiB");
  assert.equal(n["huge-page-share"].textContent, "0%");
  assert.equal(n["pages-2m"].textContent, "0");
  assert.equal(n["pages-1g"].textContent, "—");
  assert.equal(n["host-major"].textContent, "0");
  assert.equal(n["kvm-fixed"].textContent, "—");
  assert.deepEqual(rows(), [["0", "—", "—", "0"]]);
  f.tick();
  reply(f.requests[2], sample({ memoryStats: null, vcpuStats: [{ id: 0, kvmFaultsPerSecond: 4 }, { id: 1 }] }));
  await settled();
  assert.equal(n["memory-stats"].hidden, false);
  assert.equal(n["kvm-faults"].textContent, "—");
  assert.deepEqual(rows(), [["0", "4", "—", "—"], ["1", "—", "—", "—"]]);
  f.panel.close();
  assert.equal(n["memory-stats"].hidden, true);
  assert.equal(n.mapped.textContent, "—");
  assert.deepEqual(rows(), []);
});

test("older workers and stale samples clear memory counters while preserving unrelated metrics", async () => {
  const memoryStats = { hugePagePercent: 99.99, minorFaultsPerSecond: 7 };
  const vcpuStats = [{ id: 0, kvmFaultsPerSecond: 12 }];
  for (const overrides of [{}, { memoryStats: null, vcpuStats: [{ id: 0 }] }, { state: "stale", memoryStats, vcpuStats }]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ memoryStats, vcpuStats }));
    await settled();
    assert.equal(f.nodes["huge-page-share"].textContent, ">99.9%");
    f.tick();
    reply(f.requests[1], sample(overrides));
    await settled();
    assert.equal(f.nodes["memory-stats"].hidden, true);
    assert.equal(f.nodes["memory-table"].hidden, true);
    assert.equal(f.nodes["memory-note"].textContent, "Unavailable");
    assert.equal(f.nodes["vcpu-memory"].rows.length, 0);
    assert.equal(f.nodes["host-minor"].textContent, "—");
    assert.equal(f.nodes.cpu.textContent, overrides.state === "stale" ? "Unavailable" : "185.5%");
    f.panel.close();
  }
});

test("invalid memory counts, rates and percentages clear prior measurements and retry", async () => {
  for (const memoryStats of [[], false, { mappedBytes: Number.MAX_SAFE_INTEGER + 1 }, { pages1G: 1.5 },
    { pages2M: -1 }, { pages4K: "1" }, { hugePagePercent: 101 }, { kvmFaultsPerSecond: Infinity },
    { minorFaultsPerSecond: NaN }, { majorFaultsPerSecond: -1 }, { tlbFlushesPerSecond: "<img>" }]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ memoryStats: { mappedBytes: 1024, minorFaultsPerSecond: 4 } }));
    await settled();
    assert.equal(f.nodes.mapped.textContent, "1 KiB");
    assert.equal(f.nodes["memory-table"].hidden, true);
    f.tick();
    reply(f.requests[1], sample({ memoryStats }));
    await settled();
    assert.equal(f.nodes.status.textContent, "Unavailable");
    assert.equal(f.nodes.mapped.textContent, "—");
    assert.equal(f.nodes["memory-stats"].hidden, true);
    assert.equal(f.timers.size, 1);
    f.panel.close();
  }
});

const wheelLatency = {
  changed: { p50Ms: 16.25, p95Ms: 48, samples: 1234, merged: 25, timeouts: 0 },
  substantial: { p50Ms: null, p95Ms: null, samples: 0, merged: 1290, timeouts: 5 },
};

test("wheel latency shows each frame threshold, keeping missing percentiles distinct from zero", async () => {
  const f = fixture();
  const body = f.nodes["wheel-rows"];
  const rows = () => body.rows.map(r => r.cells.map(cell => cell.textContent));
  f.panel.open(row());
  assert.equal(f.nodes["wheel-note"].textContent, "Not sampled");
  reply(f.requests[0], sample({ wheelLatency }));
  await settled();
  assert.equal(f.nodes["wheel-stats"].hidden, false);
  assert.equal(f.nodes["wheel-note"].hidden, true);
  assert.equal(body.rows[0].cells[0].scope, "row");
  assert.deepEqual(rows(), [
    ["Changed", "16.3", "48", "1,234", "25", "0"],
    ["Substantial", "—", "—", "0", "1,290", "5"],
  ]);
  f.tick();
  reply(f.requests[1], sample({ wheelLatency: {
    changed: { p50Ms: 0, p95Ms: 0.02, samples: 1400, merged: 26, timeouts: 1 },
    substantial: { p50Ms: 36.2, p95Ms: 1000, samples: 111, merged: 1301, timeouts: 15 },
  } }));
  await settled();
  assert.deepEqual(rows(), [
    ["Changed", "0", "<0.1", "1,400", "26", "1"],
    ["Substantial", "36.2", "1,000", "111", "1,301", "15"],
  ]);
  f.panel.close();
  assert.equal(body.rows.length, 0);
  assert.equal(f.nodes["wheel-stats"].hidden, true);
});

test("older workers and stale samples clear wheel latency without losing other live measurements", async () => {
  for (const overrides of [{}, { wheelLatency: null }, { state: "stale", wheelLatency }]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ wheelLatency }));
    await settled();
    assert.equal(f.nodes["wheel-rows"].rows.length, 2);
    f.tick();
    reply(f.requests[1], sample(overrides));
    await settled();
    assert.equal(f.nodes["wheel-rows"].rows.length, 0);
    assert.equal(f.nodes["wheel-stats"].hidden, true);
    assert.equal(f.nodes["wheel-note"].hidden, false);
    assert.equal(f.nodes["wheel-note"].textContent, "Unavailable");
    assert.equal(f.nodes.ack.textContent, overrides.state === "stale" ? "Unavailable" : "8 ms");
    f.panel.close();
  }
});

test("invalid wheel latency counts or percentiles clear previous measurements and retry", async () => {
  for (const invalid of [
    [], {}, { ...wheelLatency, substantial: null },
    ...[{ samples: 0 }, { merged: -1 }, { samples: 1.5 }, { timeouts: Number.MAX_SAFE_INTEGER + 1 },
      { p50Ms: -1 }, { p95Ms: 1001 }, { p50Ms: 49 }, { p95Ms: "48" }, { p50Ms: null }, { p95Ms: NaN },
    ].map(fields => ({ ...wheelLatency, changed: { ...wheelLatency.changed, ...fields } })),
  ]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ wheelLatency }));
    await settled();
    f.tick();
    reply(f.requests[1], sample({ wheelLatency: invalid }));
    await settled();
    assert.equal(f.nodes.status.textContent, "Unavailable");
    assert.equal(f.nodes["wheel-rows"].rows.length, 0);
    assert.equal(f.timers.size, 1);
    f.panel.close();
  }
});

test("RDP traffic labels map VM send to download and receive to upload, with binary data totals", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0]);
  await settled();
  assert.equal(f.nodes["rdp-download"].textContent, "12.345 Mbps");
  assert.equal(f.nodes["rdp-upload"].textContent, "0.008 Mbps");
  assert.equal(f.nodes["data-sent"].textContent, "3 GiB");
  assert.equal(f.nodes["data-received"].textContent, "128 KiB");
  f.tick();
  reply(f.requests[1], sample({ network: { sentBytes: 4 * 1024 ** 3, receivedBytes: 256 * 1024, sentMbps: 1.25, receivedMbps: 0.00008 } }));
  await settled();
  assert.equal(f.nodes["rdp-download"].textContent, "1.25 Mbps");
  assert.equal(f.nodes["rdp-upload"].textContent, "<0.001 Mbps");
  assert.equal(f.nodes["data-sent"].textContent, "4 GiB");
  assert.equal(f.nodes["data-received"].textContent, "256 KiB");
  f.panel.close();
});

test("zero RDP traffic and unmeasured rates stay distinct", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0], sample({ network: { sentBytes: 0, receivedBytes: 0, sentMbps: 0, receivedMbps: null } }));
  await settled();
  assert.equal(f.nodes["rdp-download"].textContent, "0 Mbps");
  assert.equal(f.nodes["rdp-upload"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "0 B");
  assert.equal(f.nodes["data-received"].textContent, "0 B");
  f.tick();
  reply(f.requests[1], sample({ network: { sentBytes: 5, receivedBytes: 7, sentMbps: null, receivedMbps: 0 } }));
  await settled();
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["rdp-upload"].textContent, "0 Mbps");
  assert.equal(f.nodes["data-sent"].textContent, "5 B");
  assert.equal(f.nodes["data-received"].textContent, "7 B");
  f.panel.close();
});

test("RDP data totals scale from bytes through tebibytes", async () => {
  for (const [value, expected] of [
    [0, "0 B"], [1023, "1,023 B"], [1024, "1 KiB"], [1536, "1.5 KiB"],
    [1024 ** 2, "1 MiB"], [1024 ** 3, "1 GiB"], [1024 ** 4, "1 TiB"],
    [Number.MAX_SAFE_INTEGER, "8,192 TiB"],
  ]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ network: { sentBytes: value, receivedBytes: value, sentMbps: null, receivedMbps: null } }));
    await settled();
    assert.equal(f.nodes.status.textContent, "Live");
    assert.equal(f.nodes["data-sent"].textContent, expected);
    assert.equal(f.nodes["data-received"].textContent, expected);
    f.panel.close();
  }
});

test("older or unavailable RDP counters do not hide other live measurements", async () => {
  for (const network of [undefined, null]) {
    const f = fixture();
    f.panel.open(row());
    const data = sample({ network });
    if (network === undefined) delete data.network;
    reply(f.requests[0], data);
    await settled();
    assert.equal(f.nodes.status.textContent, "Live");
    assert.equal(f.nodes.cpu.textContent, "185.5%");
    for (const name of ["rdp-download", "rdp-upload", "data-sent", "data-received"]) {
      assert.equal(f.nodes[name].textContent, "Unavailable");
    }
    f.panel.close();
  }
});

test("malformed RDP counters and rates clear previous measurements and retry", async () => {
  const valid = sample().network;
  const invalid = [false, "<script>", [], {}, { ...valid, sentMbps: undefined }, { ...valid, receivedBytes: undefined }];
  for (const field of ["sentBytes", "receivedBytes"]) {
    for (const value of [-1, 1.5, Number.MAX_SAFE_INTEGER + 1, NaN, Infinity, "123", null]) {
      invalid.push({ ...valid, [field]: value });
    }
  }
  for (const field of ["sentMbps", "receivedMbps"]) {
    for (const value of [-1, NaN, Infinity, "12.5"]) invalid.push({ ...valid, [field]: value });
  }
  for (const network of invalid) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0]);
    await settled();
    f.tick();
    reply(f.requests[1], sample({ network }));
    await settled();
    assert.equal(f.nodes.status.textContent, "Unavailable");
    for (const name of ["rdp-download", "rdp-upload", "data-sent", "data-received"]) {
      assert.equal(f.nodes[name].textContent, "Not sampled");
    }
    assert.equal(f.timers.size, 1);
    f.panel.close();
  }
});

test("only one request is in flight and a close clears both values and timers", async () => {
  const f = fixture();
  f.panel.open(row());
  f.panel.update(row());
  assert.equal(f.requests.length, 1);
  assert.equal(f.timers.size, 0);
  reply(f.requests[0]);
  await settled();
  f.tick();
  assert.equal(f.requests.length, 2);
  assert.equal(f.timers.size, 0);
  f.panel.close();
  assert.equal(f.requests[1].options.signal.aborted, true);
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
  reply(f.requests[1]);
  await settled();
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
  assert.equal(f.timers.size, 0);
});

test("late responses cannot cross VM selection and cancelled work settles before the next fetch", async () => {
  const f = fixture();
  f.panel.open(row("first"));
  f.panel.open(row("second"));
  assert.equal(f.requests[0].options.signal.aborted, true);
  assert.equal(f.requests.length, 1);
  reply(f.requests[0]);
  await settled();
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
  assert.equal(f.requests.length, 2);
  assert.equal(f.requests[1].url, "/vms/second/performance");
  reply(f.requests[1], sample({ cpuPercent: 12, network: { sentBytes: 0, receivedBytes: 17, sentMbps: null, receivedMbps: null } }));
  await settled();
  assert.equal(f.nodes.cpu.textContent, "12%");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "0 B");
  assert.equal(f.nodes["data-received"].textContent, "17 B");
  assert.equal(f.nodes.subtitle.textContent, "Office second");
  f.panel.close();
});

test("hidden pages abort and clear, then fetch fresh data on return", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0]);
  await settled();
  f.visible(false);
  assert.equal(f.timers.size, 0);
  assert.equal(f.nodes.status.textContent, "Paused");
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
  f.visible(true);
  assert.equal(f.requests.length, 2);
  f.visible(false);
  assert.equal(f.requests[1].options.signal.aborted, true);
  reply(f.requests[1]);
  await settled();
  assert.equal(f.nodes.status.textContent, "Paused");
  assert.equal(f.timers.size, 0);
  f.panel.close();
});

test("inventory refresh preserves samples but a restart clears them immediately", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0]);
  await settled();
  f.panel.update({ ...row(), vmName: "Renamed" });
  assert.equal(f.nodes.cpu.textContent, "185.5%");
  assert.equal(f.nodes.subtitle.textContent, "Renamed");
  assert.equal(f.requests.length, 1);
  f.panel.update(row("vm-one", "starting"));
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
  assert.equal(f.nodes.frames.textContent, "Not sampled");
  assert.equal(f.requests.length, 2);
  reply(f.requests[1], sample({ state: "starting", sampledAt: null }));
  await settled();
  assert.equal(f.nodes.status.textContent, "Starting");
  assert.equal(f.nodes.cpu.textContent, "Unavailable");
  f.panel.close();
});

test("stale and stopped responses hide runtime numbers instead of claiming zero", async () => {
  for (const state of ["stale", "stopped", "unavailable"]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0], sample({ state }));
    await settled();
    assert.equal(f.nodes.status.textContent.toLowerCase(), state);
    assert.equal(f.nodes.cpu.textContent, "Unavailable");
    assert.equal(f.nodes.frames.textContent, "Unavailable");
    for (const name of ["rdp-download", "rdp-upload", "data-sent", "data-received"]) {
      assert.equal(f.nodes[name].textContent, "Unavailable");
    }
    assert.equal(f.nodes["guest-memory"].textContent, "4 GiB");
    f.panel.close();
  }
});

test("failed or malformed samples clear old metrics and retry without displaying server text", async () => {
  for (const failure of [null, sample({ cpuPercent: NaN }), sample({ state: "<script>" }), sample({ encoder: "<img>" }), sample({ encoder: "nvenc" })]) {
    const f = fixture();
    f.panel.open(row());
    reply(f.requests[0]);
    await settled();
    f.tick();
    if (failure === null) f.requests[1].reject(new Error("private backend failure"));
    else reply(f.requests[1], failure);
    await settled();
    assert.equal(f.nodes.status.textContent, "Unavailable");
    assert.equal(f.nodes.cpu.textContent, "Not sampled");
    assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
    assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
    assert.equal(f.nodes["sampled-at"].textContent, "Not sampled");
    assert.doesNotMatch(f.nodes.message.textContent, /private|script|img/);
    assert.equal(f.timers.size, 1);
    f.panel.close();
  }
});

test("expired sessions stop performance polling", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0], null, 401);
  await settled();
  assert.equal(f.expired(), true);
  assert.equal(f.timers.size, 0);
  assert.equal(f.nodes.cpu.textContent, "Not sampled");
  assert.equal(f.nodes["rdp-download"].textContent, "Not sampled");
  assert.equal(f.nodes["data-sent"].textContent, "Not sampled");
});

test("unchanged live samples do not repeat live-region state announcements", async () => {
  const f = fixture();
  f.panel.open(row());
  reply(f.requests[0]);
  await settled();
  const changes = [];
  let value = f.nodes.status.textContent;
  Object.defineProperty(f.nodes.status, "textContent", {
    get: () => value,
    set(next) { value = next; changes.push(next); },
  });
  f.tick();
  reply(f.requests[1], sample({ cpuPercent: 22 }));
  await settled();
  assert.deepEqual(changes, []);
  assert.equal(f.nodes.cpu.textContent, "22%");
  f.panel.close();
});

// These verify the server template/controller contract. The DOM-independent
// lifecycle tests above do not replace a browser layout or screen-reader test.
test("dashboard markup wires the accessible, progressively enhanced performance dialog", () => {
  const html = readFileSync(path.join(__dirname, "dashboard.html"), "utf8");
  const script = readFileSync(path.join(__dirname, "dashboard.js"), "utf8");
  const css = readFileSync(path.join(__dirname, "static/dashboard.css"), "utf8");
  assert.match(html, /<button[^>]*data-performance[^>]*aria-haspopup="dialog"[^>]*aria-controls="performance-modal"[^>]*hidden>/);
  assert.match(html, /id="performance-modal"[^>]*hidden aria-hidden="true"/);
  assert.match(html, /role="dialog" aria-modal="true" aria-labelledby="performance-title" aria-describedby="performance-description" tabindex="-1"/);
  assert.match(html, /id="performance-status" role="status" aria-live="polite" aria-atomic="true"/);
  assert.match(html, /aria-labelledby="performance-wheel-title" aria-describedby="performance-wheel-description"/);
  assert.match(html, /<th scope="col">P50 \(ms\)<\/th><th scope="col">P95 \(ms\)<\/th>/);
  assert.match(html, /<noscript>[\s\S]*Enable JavaScript to view live DevBox performance/);
  assert.match(html, /<dt>RDP download<\/dt><dd id="performance-rdp-download">[\s\S]*?VM → client/);
  assert.match(html, /<dt>RDP upload<\/dt><dd id="performance-rdp-upload">[\s\S]*?Client → VM/);
  assert.match(html, /RDP traffic across all connections; totals reset when the VM restarts\./);
  for (const name of Object.keys(fixture().nodes)) {
    assert.equal(html.split('id="performance-' + name + '"').length - 1, 1, name + " must have exactly one DOM node");
  }
  assert.match(script, /querySelectorAll\("\[data-info\], \[data-performance\], \[data-remove\]"\)/);
  assert.match(script, /main\.inert = true/);
  assert.match(script, /main\.inert = false/);
  assert.match(script, /event\.key === "Escape"[\s\S]*closeModal\(\)/);
  assert.match(script, /const target = previousFocus[\s\S]*replacement \|\| openCreate;\s*target\.focus\(\)/);
  assert.match(script, /if \(row\) vmPerformance\.update\(row\.dataset\);\s*else closeModal\(\)/);
  assert.match(css, /@media \(max-width: 575\.98px\)\s*\{\s*\.performance-grid\s*\{\s*grid-template-columns: minmax\(0, 1fr\)/);
});
