"use strict";

// Only for dedicated compatibility targets accepting software authenticators.
// The production gateway has no test login endpoint or assertion bypass.
const fs = require("node:fs");
const assert = require("node:assert/strict");
const { chromium } = require("playwright-core");

async function enroll(page, cdp, authenticatorId, target, username, code, path) {
    assert(code && path && !fs.existsSync(path));
    await page.evaluate(async ({ username, code }) => {
        async function send(path, data) {
            const response = await fetch(path, {
                method: "POST", redirect: "error", headers: { "Content-Type": "application/json" },
                body: JSON.stringify(data)
            });
            if (!response.ok) throw Error();
            return response.json();
        }
        const { publicKey } = await send("/auth/begin", { action: "enroll", code });
        if (publicKey.user.name !== username || publicKey.rp.id !== location.hostname) throw Error();
        const key = await navigator.credentials.create({
            publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(publicKey)
        });
        const result = await send("/auth/finish", key.toJSON());
        if (!result.ok || result.code) throw Error(); // Ordinary test users only.
    }, { username, code });
    const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId });
    assert.equal(credentials.length, 1);
    const credential = credentials[0];
    assert(credential.isResidentCredential && credential.rpId === target.hostname);
    fs.writeFileSync(path, JSON.stringify({ origin: target.origin, username, credential }),
        { flag: "wx", mode: 0o600 });
}

async function sign(page, cdp, authenticatorId, target, username, fixture) {
    // The test runner retains the challenge cookie. A private pipe carries
    // only this one WebAuthn request and its response, never a session cookie.
    assert(!process.stdin.isTTY && !process.stdout.isTTY);
    const { origin, username: owner, credential } = JSON.parse(fixture);
    assert(origin === target.origin && owner === username && credential.rpId === target.hostname);
    const { publicKey } = JSON.parse(fs.readFileSync(0, "utf8"));
    assert(publicKey.rpId === target.hostname && publicKey.userVerification === "required");
    // Hosted CI machines are ephemeral. Give each serialized test a later
    // virtual counter without disabling the server's counter checks.
    credential.signCount = Math.floor(Date.now() / 1000);
    await cdp.send("WebAuthn.addCredential", { authenticatorId, credential });
    const result = await page.evaluate(async options => {
        const key = await navigator.credentials.get({
            publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options)
        });
        return key.toJSON();
    }, publicKey);
    process.stdout.write(JSON.stringify(result));
}

async function run() {
    const target = new URL(process.env.RDP_TEST_URL);
    const username = process.env.RDP_TEST_USERNAME;
    assert(target.protocol === "https:" && target.href === target.origin + "/" && username);
    const invite = process.env.RDP_TEST_INVITE;
    const fixture = process.env.RDP_TEST_PASSKEY;
    for (const name of Object.keys(process.env)) {
        if (name.startsWith("RDP_TEST_")) delete process.env[name];
    }
    const browser = await chromium.launch({ channel: "chrome", args: ["--no-proxy-server"] });
    try {
        const page = await browser.newPage();
        const cdp = await page.context().newCDPSession(page);
        await cdp.send("WebAuthn.enable");
        const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
            options: {
                protocol: "ctap2", transport: "usb", hasResidentKey: true,
                hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true
            }
        });
        const response = await page.goto(target.origin + "/login");
        assert(response.ok() && page.url() === target.origin + "/login");
        if (process.argv[2] === "enroll") {
            await enroll(page, cdp, authenticatorId, target, username, invite, process.argv[3]);
        } else {
            assert.equal(process.argv[2], "assert");
            await sign(page, cdp, authenticatorId, target, username, fixture);
        }
    } finally {
        await browser.close();
    }
}

run().catch(() => {
    // Browser errors and assertion arguments may contain credentials.
    console.error("WebAuthn test fixture failed. Check the isolated gateway, user and credential.");
    process.exitCode = 1;
});
