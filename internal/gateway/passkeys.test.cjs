"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = readFileSync(path.join(__dirname, "static", "passkeys.js"), "utf8");

function loginPage(secure = true) {
  const elements = {};
  for (const id of ["registration", "registration-help", "register-key", "enroll", "enrollment-code",
                    "security-notice", "passkey-login"]) {
    elements[id] = {
      disabled: true, value: "", focus() {},
      addEventListener(event, callback) { this[event] = callback; },
    };
  }
  const requests = [];
  let expiry;
  const window = {
    isSecureContext: secure,
    location: { replace(url) { this.path = url; } },
    addEventListener(event, callback) { this[event] = callback; },
    setTimeout(callback, ms) { expiry = { callback, ms }; return 1; },
    clearTimeout() { expiry = undefined; },
  };
  class PublicKeyCredential {
    static parseCreationOptionsFromJSON(options) { return options; }
    static parseRequestOptionsFromJSON(options) { return options; }
    toJSON() { return { id: "credential" }; }
  }
  window.PublicKeyCredential = PublicKeyCredential;
  let next = { ok: true, code: "backup" };
  const credentials = {
    create: async () => new PublicKeyCredential(),
    get: async () => new PublicKeyCredential(),
  };
  vm.runInNewContext(source, {
    window, PublicKeyCredential, navigator: { credentials }, URLSearchParams,
    document: {
      getElementById: id => elements[id],
      querySelectorAll: () => [elements["register-key"], elements["passkey-login"]],
    },
    fetch: async (url, options) => {
      requests.push({url, body: JSON.parse(options.body), method: options.method});
      const result = url === "/auth/begin" ? {publicKey: {}} : next;
      return {ok: result.ok !== false, json: async () => result};
    },
  });
  return {
    elements, window, credentials, requests, expiry: () => expiry, next: value => { next = value; },
    submit: async () => {
      elements.enroll.submit({preventDefault() {}});
      await new Promise(resolve => setImmediate(resolve));
    },
  };
}

test("Administrator can retry a cancelled backup key prompt without losing enrollment", async () => {
  const page = loginPage();
  const field = page.elements["enrollment-code"];
  field.value = "invitation";
  await page.submit();
  assert.equal(field.value, "backup");
  assert.equal(page.expiry().ms, 600000);
  const create = page.credentials.create;
  page.credentials.create = async () => { throw new DOMException("cancelled", "NotAllowedError"); };
  await page.submit();
  assert.equal(field.value, "backup");
  assert.match(page.elements["security-notice"].textContent, /cancelled/);
  page.credentials.create = create;
  page.next({ok: true});
  await page.submit();
  assert.equal(field.value, "");
  assert.equal(page.expiry(), undefined);
  assert.deepEqual(page.requests.filter(r => r.url === "/auth/begin").map(r => r.body.code),
    ["invitation", "backup", "backup"]);
  assert.ok(page.requests.every(r => r.method === "POST" && !r.url.includes("?")));
});

test("Leaving the page or timing out clears a pending backup code", async () => {
  for (const event of ["pagehide", "timeout"]) {
    const page = loginPage();
    const field = page.elements["enrollment-code"];
    field.value = "invitation";
    await page.submit();
    if (event === "pagehide") page.window.pagehide();
    else page.expiry().callback();
    assert.equal(field.value, "");
    assert.equal(page.expiry(), undefined);
  }
});

test("Sign-in requires a secure context and a successful server response", async () => {
  const insecure = loginPage(false);
  assert.ok(insecure.elements["passkey-login"].disabled && insecure.elements["register-key"].disabled);
  assert.match(insecure.elements["security-notice"].textContent, /HTTPS/);
  const page = loginPage();
  page.next({ok: false, error: "Verification failed"});
  await page.elements["passkey-login"].click();
  assert.equal(page.window.location.path, undefined);
  assert.equal(page.elements["security-notice"].textContent, "Verification failed");
  page.next({ok: true});
  await page.elements["passkey-login"].click();
  assert.equal(page.window.location.path, "/");
  assert.deepEqual(page.requests[0].body, {action: "login"});
});

test("generic verification remains unscoped and requires a returned proof", async () => {
  const page = loginPage();
  page.next({ok: true});
  await assert.rejects(page.window.devboxVerify(), /Verify your passkey again/);
  assert.deepEqual(page.requests[0].body, {action: "verify"});
});

// Exercise the real form listeners and shared passkey helper. Keep polling
// disabled and return an empty inventory after a successful deletion.
function deletePage(admin) {
  const script = admin ? "admin" : "dashboard";
  const html = readFileSync(path.join(__dirname, script + ".html"), "utf8");
  assert.match(html, /src="\/static\/passkeys\.js"[\s\S]*src="\/static\/(admin|dashboard)\.js"/);
  const page = loginPage();
  const posts = [];
  const handlers = {};
  const row = {dataset: {vmId: "vm-123", vmName: "Work", vmOwner: "alice"}};
  const target = (admin ? "/admin" : "") + "/vms/vm-123/delete";
  class Element {
    dataset = {};
    options = [];
    childNodes = [];
    classList = {add() {}, remove() {}, toggle() {}};
    setAttribute() {}
    focus() {}
    addEventListener() {}
    querySelectorAll() { return []; }
    closest(selector) {
      if (selector === "[data-remove]" && this.dataset.remove) return this;
      return selector === "[data-vm-id]" ? row : null;
    }
    append(value) { if (typeof value === "string") this.textContent = value; }
    replaceChildren(...children) { this.childNodes = children; }
  }
  class HTMLFormElement extends Element {}
  const nodes = {};
  const form = nodes["remove-form"] = new HTMLFormElement();
  const document = {
    hidden: true, body: new Element(),
    addEventListener(name, fn) { handlers[name] = fn; },
    getElementById(id) { return nodes[id] ??= new Element(); },
    querySelectorAll() { return []; },
    querySelector(selector) { return selector === 'input[name="csrf"]' ? null : new Element(); },
    createElement() { return new Element(); },
    createTextNode(value) { return value; },
  };
  page.window.confirm = () => true;
  page.window.setInterval = () => {};
  vm.runInNewContext(readFileSync(path.join(__dirname, script + ".js"), "utf8"), {
    document, window: page.window, URL, URLSearchParams, setTimeout, clearTimeout,
    location: {href: "https://gateway.test/", hash: ""}, Element, HTMLFormElement,
    DOMParser: class { parseFromString() { return document; } },
    FormData: class { constructor() { return [["csrf", "csrf-token"]]; } },
    fetch: async (url, options) => {
      posts.push({url, ...options});
      return {url: "https://gateway.test/", status: 200, ok: true, headers: new Headers(), text: async () => ""};
    },
  });
  if (admin) {
    form.dataset.adminAction = "delete-vm";
    form.action = target;
  } else {
    assert.match(html, /data-remove="\/vms\/\{\{\.ID\}\}\/delete"/);
    form.dataset.vmAction = "delete";
    const button = new Element();
    button.dataset.remove = target;
    handlers.click({target: button, preventDefault() {}});
    assert.equal(nodes["remove-name"].textContent, "Work");
  }
  return {...page, form, nodes, target, posts,
    submit: () => handlers.submit({target: form, preventDefault() {}})};
}

for (const admin of [false, true]) {
  const role = admin ? "admin" : "owner";
  test(role + " deletion verifies the selected VM and sends the proof with the original form", async () => {
    const page = deletePage(admin);
    page.next({ok: true, verification: "fresh-proof"});
    const submitted = page.submit();
    page.form.action = "/vms/other/delete";
    await submitted;
    assert.deepEqual(page.requests.map(r => r.url), ["/auth/begin", "/auth/finish"]);
    assert.deepEqual(page.requests[0].body, {action: "verify", purpose: "delete-vm", vm: "vm-123"});
    assert.equal(page.posts.length, 1);
    const [post] = page.posts;
    assert.equal(post.url, page.target);
    assert.equal(post.method, "POST");
    assert.equal(post.headers["X-DevBox-Verification"], "fresh-proof");
    assert.equal(post.body.toString(), "csrf=csrf-token");
    assert.equal(page.nodes["action-area"].childNodes[0].textContent, "DevBox removed.");
  });

  test(role + " deletion is cancelled when passkey verification is cancelled", async () => {
    const page = deletePage(admin);
    page.credentials.get = async () => { throw new DOMException("cancelled", "NotAllowedError"); };
    await page.submit();
    assert.equal(page.posts.length, 0);
    assert.match(page.nodes["action-area"].childNodes[0].textContent, /cancelled/);
    if (!admin) assert.match(page.nodes["remove-error"].textContent, /cancelled/);
  });
}
