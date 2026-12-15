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
