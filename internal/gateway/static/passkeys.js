"use strict";

(() => {
  const byID = (id) => document.getElementById(id);
  const notice = byID("security-notice");
  function show(message, style = "secondary") {
    if (!notice) return;
    notice.className = "alert alert-" + style;
    notice.textContent = message;
    notice.hidden = false;
    notice.focus();
  }

  async function post(url, body, verification) {
    const headers = {};
    if (verification) headers["X-DevBox-Verification"] = verification;
    if (!(body instanceof URLSearchParams)) {
      headers["Content-Type"] = "application/json";
      body = JSON.stringify(body);
    }
    const response = await fetch(url, {method: "POST", cache: "no-store", credentials: "same-origin", headers, body});
    if (response.redirected) {
      window.location.replace("/login");
      throw new Error("Please sign in again.");
    }
    const result = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(result.error || "The gateway could not complete the request. Please try again.");
    return result;
  }

  function supported() {
    return window.isSecureContext && window.PublicKeyCredential?.parseCreationOptionsFromJSON &&
      window.PublicKeyCredential?.parseRequestOptionsFromJSON && PublicKeyCredential.prototype.toJSON;
  }
  async function authenticate(action, {code, verification, purpose, vm} = {}) {
    if (!supported()) throw new Error("Open this page over HTTPS in a current browser with passkey support.");
    try {
      const options = await post("/auth/begin", {action, code, purpose, vm}, verification);
      const create = action === "enroll" || action === "add";
      const credential = create
        ? await navigator.credentials.create({publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options.publicKey)})
        : await navigator.credentials.get({publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options.publicKey)});
      if (!credential) throw new Error("No credential was selected.");
      const result = await post("/auth/finish", credential.toJSON());
      if (!result.ok) throw new Error("Verification failed. Try again.");
      return result;
    } catch (error) {
      if (error.name === "NotAllowedError" || error.name === "AbortError")
        throw new Error("Verification was cancelled or timed out. Check your key and try again.");
      if (error.name === "InvalidStateError")
        throw new Error("This key is already registered. Use a different security key.");
      throw error;
    }
  }

  async function verify({purpose, vm} = {}) {
    const result = await authenticate("verify", {purpose, vm});
    if (!result.verification) throw new Error("Verify your passkey again.");
    return result.verification;
  }

  // The dashboard and admin forms also need fresh, single-use assertions.
  window.devboxVerify = verify;
  if (!notice) return;
  if (!supported()) {
    show("Open this page over HTTPS in a current browser with passkey support.", "danger");
    return;
  }
  let pending = false;
  async function run(task) {
    if (pending) return;
    pending = true;
    const buttons = Array.from(document.querySelectorAll("button:enabled"));
    buttons.forEach(button => { button.disabled = true; });
    show("Follow your browser’s passkey instructions.");
    try {
      await task();
    } catch (error) {
      show(error.message, "danger");
    } finally {
      buttons.forEach(button => { button.disabled = false; });
      pending = false;
    }
  }

  const login = byID("passkey-login");
  if (login) {
    login.disabled = byID("register-key").disabled = false;
    login.addEventListener("click", () => run(async () => {
      await authenticate("login");
      window.location.replace("/");
    }));
    const enrollment = byID("enrollment-code");
    const help = byID("registration-help");
    const initialHelp = help.textContent;
    let backupTimer;
    function clearEnrollment() {
      window.clearTimeout(backupTimer);
      enrollment.value = "";
      byID("register-key").textContent = "Register key";
      help.textContent = initialHelp;
    }
    window.addEventListener("pagehide", clearEnrollment);
    byID("enroll").addEventListener("submit", (event) => {
      event.preventDefault();
      run(async () => {
        // A cancelled key prompt leaves the invitation valid for another try.
        const result = await authenticate("enroll", {code: enrollment.value.trim()});
        clearEnrollment();
        if (result.code) {
          enrollment.value = result.code;
          byID("register-key").textContent = "Register backup key";
          backupTimer = window.setTimeout(clearEnrollment, 600000);
          help.textContent = "Your backup code is filled in. It expires in 10 minutes.";
          show("First key saved. Switch to a different security key to finish setting up your administrator account.", "info");
        } else {
          byID("registration").open = false;
          show("Registration complete. Sign in with your passkey.", "success");
        }
      });
    });
    return;
  }

  const security = byID("security");
  const invitation = byID("invitation");
  const output = byID("invite-code");
  let inviteTimer;
  function clearCode() {
    if (!output) return;
    output.value = "";
    invitation.hidden = true;
    window.clearTimeout(inviteTimer);
  }
  window.addEventListener("pagehide", clearCode);
  byID("copy-code")?.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(output.value);
      show("Code copied. Share it through a trusted channel.", "success");
    } catch {
      output.select();
      show("Copy the selected invitation code.", "info");
    }
  });
  byID("close-code")?.addEventListener("click", () => {clearCode(); window.location.reload();});

  let addToken = "";
  byID("add-key")?.addEventListener("click", () => run(async () => {
    if (!addToken) {
      addToken = await verify();
      byID("add-key").textContent = "Register another key";
      show("Verified. Switch to your new key, then select Register another key within one minute.", "info");
      return;
    }
    const token = addToken;
    addToken = "";
    byID("add-key").textContent = "Add a passkey";
    await authenticate("add", {verification: token});
    window.location.reload();
  }));

  for (const form of document.querySelectorAll("[data-security]")) {
    form.addEventListener("submit", event => {
      event.preventDefault();
      if (pending) return;
      const action = form.dataset.security;
      const body = new URLSearchParams(new FormData(form));
      body.set("csrf", security.dataset.csrf);
      const name = body.get("username") || form.closest("[data-username]")?.dataset.username;
      if (action === "reset-rdp") {
        if (body.get("guest_password") !== body.get("guest_password_confirm")) {
          show("Passwords must match.", "danger");
          return;
        }
        form.elements.guest_password.value = form.elements.guest_password_confirm.value = "";
      }
      const confirmation = {
        "remove-key": "Remove this passkey and sign out all your sessions?",
        "replace-invitation": "Replace the invitation for " + name + "? The previous code will stop working.",
        disable: "Disable " + name + " and end their sessions?",
        "reset-rdp": "Reset this RDP password and end active connections to the selected desktop?",
      }[action];
      if (confirmation && !window.confirm(confirmation)) return;
      run(async () => {
        clearCode();
        const result = await post(form.action, body, await verify());
        if (result.code) {
          form.reset();
          byID("invitee").textContent = name;
          output.value = result.code;
          invitation.hidden = false;
          inviteTimer = window.setTimeout(() => {clearCode(); window.location.reload();}, 600000);
          show("Invitation created. Select Done after sharing the code.", "success");
        } else if (action === "reset-rdp") {
          show("RDP password changed. Download a new RDP file to reconnect. Your Linux password is unchanged.", "success");
        } else if (action === "remove-key") {
          window.location.replace("/login");
        } else {
          window.location.reload();
        }
      });
    });
  }
})();
