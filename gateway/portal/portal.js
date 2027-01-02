"use strict";

const view = document.querySelector("#view");
const nav = document.querySelector("nav");
const logout = document.querySelector("#logout");
const modal = document.querySelector("dialog");
const box = document.querySelector("#dialog-body");
const alertBox = document.querySelector("#alert");
const notice = document.querySelector("#notice");
let state, timer, expiryTimer;

// Dynamic names, IDs and secret material are text, never HTML.
function el(tag, text = "", cls = "") {
  const node = document.createElement(tag);
  node.className = cls;
  node.textContent = text;
  return node;
}
function group(cls, ...children) {
  const node = el("div", "", cls);
  node.append(...children);
  return node;
}
function showError(error) {
  const target = modal.open ? modal.querySelector("[role=alert]") : alertBox;
  target.hidden = false;
  target.textContent = error.message;
  target.scrollIntoView({block: "nearest"});
}
function clearErrors() {
  alertBox.hidden = modal.querySelector("[role=alert]").hidden = true;
}
function announce(text) {
  clearTimeout(timer);
  notice.textContent = text;
  timer = setTimeout(() => notice.textContent = "", 4500);
}
async function run(button, fn) {
  clearErrors();
  button.disabled = true;
  try { await fn(); } catch (error) { showError(error); }
  finally { button.disabled = false; }
}
function button(text, fn, cls = "") {
  const b = el("button", text, cls);
  b.type = "button";
  b.onclick = () => run(b, fn);
  return b;
}
function field(form, name, title, type = "text", value = "") {
  const label = el("label", title);
  const input = el("input");
  Object.assign(input, {name, type, value, required: true});
  label.append(input);
  form.append(label);
  return input;
}
function submit(form, title, fn, cls = "primary") {
  const b = el("button", title, cls);
  b.type = "submit";
  form.append(group("actions", b));
  form.onsubmit = e => {
    e.preventDefault();
    if (!b.disabled) run(b, fn);
  };
}
function dialog(title, ...content) {
  clearErrors();
  const h = el("h2", title);
  h.id = "dialog-title";
  box.replaceChildren(h, ...content);
  if (!modal.open) modal.showModal();
  modal.scrollTop = 0;
  (box.querySelector("input:not(:disabled),button") || document.querySelector("#close")).focus();
}
function dismiss() {
  if (modal.open) modal.close();
  box.replaceChildren();
}
document.querySelector("#close").onclick = dismiss;
modal.oncancel = e => { e.preventDefault(); dismiss(); };

async function call(action, input = {}) {
  const response = await fetch(`/control/${action}`, {
    method: "POST", headers: {"Content-Type": "application/json"},
    body: JSON.stringify(input), cache: "no-store"
  });
  if (response.status === 401) {
    signIn();
    throw new Error("Your session ended. Sign in again.");
  }
  if (!response.headers.get("Content-Type")?.includes("application/json")) {
    throw new Error("The gateway did not accept this request. Check the private HTTPS address.");
  }
  const data = await response.json();
  if (!response.ok) throw new Error(data.error || "Operation failed. Refresh to check the current state.");
  return data;
}

function qrImage(src, alt) {
  const img = el("img", "", "qr");
  Object.assign(img, {src, alt});
  return img;
}
function factors(form, setup = false) {
  const password = field(form, "password", setup ? "Create a password" : "Password", "password");
  password.autocomplete = setup ? "new-password" : "current-password";
  if (setup) {
    password.minLength = 12;
    form.append(el("small", "At least 12 characters, up to 72 bytes."));
  }
  const code = field(form, "code", "Authenticator code");
  Object.assign(code, {autocomplete: "one-time-code", inputMode: "numeric", pattern: "[0-9]{6}", maxLength: 6, placeholder: "6 digits"});
}
function signIn(mode = "login", token, key) {
  dismiss();
  clearErrors();
  announce("");
  generation++;
  document.title = "HandsetBridge | Owner sign-in";
  state = null;
  nav.hidden = logout.hidden = true;
  clearTimeout(expiryTimer);
  const form = el("form", "", "login");
  view.replaceChildren(form);
  view.setAttribute("aria-busy", "false");
  if (mode === "setup") {
    form.append(el("h1", "Set up the owner"), el("p", "Run setup-admin on the gateway and paste the 15-minute token here."));
    field(form, "token", "Setup token", "password").autocomplete = "off";
  } else {
    if (key) {
      form.append(el("h1", "Connect an authenticator"), el("p", "Scan this code in your authenticator app, or enter the setup key manually."),
        qrImage(key.qr, "Authenticator enrollment QR code"), el("output", key.secret));
    } else {
      form.append(el("h1", "Owner sign-in"), el("p", "Manage paired phones and app access."));
    }
    factors(form, !!key);
  }
  submit(form, mode === "login" ? "Sign in" : key ? "Enable MFA and sign in" : "Continue", async () => {
    const input = Object.fromEntries(new FormData(form));
    if (token) input.token = token;
    const result = await call(mode, input);
    if (mode === "setup") return signIn("enroll", input.token, result);
    form.reset();
    location.hash = "phones";
    try {
      await refresh();
    } catch (err) {
      signIn();
      throw err;
    }
  });
  form.append(mode === "login" ? button("First time? Set up owner access", () => signIn("setup"), "link")
    : button("Back to sign-in", () => signIn(), "link"));
}

const time = raw => raw ? new Date(raw).toLocaleString(undefined, {dateStyle: "medium", timeStyle: "short"}) : "Never";
const active = app => !app.revoked && (!app.expires_at || Date.parse(app.expires_at) > Date.now());
const eligible = phone => !["restore-required", "revoked"].includes(phone.sync_state);
const simName = sim => [sim.display_name || sim.carrier || "SIM", sim.slot >= 0 ? `slot ${sim.slot + 1}` : "", sim.active ? "" : "inactive"].filter(Boolean).join(" · ");
const grants = {metadata: "Metadata", bodies: "Read content", send: "Send", contacts: "Contacts", contacts_write: "Edit contacts"};
const permissions = app => app.grants.map(g => grants[g]).join(", ") || "None";
const appsFor = phone => state.apps.filter(app => active(app) && (app.all_phones || app.scope?.some(t => t.device_id === phone.device_id)));
const status = (text, cls = "") => el("span", text, `state ${cls}`);
const intro = (heading, note) => group("", el("h1", heading), el("p", note));
const count = (n, label) => `${n} ${label}${n === 1 ? "" : "s"}`;

function facts(pairs) {
  const dl = el("dl");
  for (const [name, value] of pairs) {
    const dd = el("dd");
    dd.append(value);
    dl.append(group("", el("dt", name), dd));
  }
  return dl;
}
function cell(label, value) {
  const span = el("span", value);
  span.dataset.label = label;
  return span;
}
function list(type, headings) {
  return group("list", group(`grid labels ${type}`, ...headings.map(h => el("span", h))));
}
function record(type, id, cells, detail) {
  const details = el("details");
  details.dataset.id = id;
  const row = el("summary", "", `grid ${type}`);
  row.append(...cells);
  details.append(row, detail);
  return details;
}
function confirmAction(title, note, label, action, input = {}) {
  const cancel = button("Cancel", dismiss);
  dialog(title, el("p", note), group("actions", button(label, async () => {
    const result = await call(action, input);
    dismiss();
    if (result.token) showKey(result.token);
    await refresh();
    if (!result.token) announce("Changes saved.");
  }, "danger"), cancel));
  cancel.focus();
}
function copy(text, title) {
  const b = button(title, async () => {
    await navigator.clipboard.writeText(text);
    b.textContent = "Copied";
  });
  return b;
}
function showKey(token) {
  dialog("Save this API key", el("p", "This is the only time the key is shown. Store it in your app’s secret manager. It works with both the JSON API and MCP."),
    el("output", token), group("actions", copy(token, "Copy API key"), button("Done", dismiss, "primary")));
}
function originField(form) {
  const input = field(form, "origin", "Gateway address", "url", state.origin);
  input.placeholder = "https://gateway.example.com:8443";
  form.append(el("small", "Use the HTTPS address your apps and phones can reach, not this private portal."));
  return input;
}
function pairPhone() {
  const form = el("form");
  const origin = originField(form);
  submit(form, "Generate pairing code", async () => {
    const result = await call("pair", {origin: origin.value});
    dialog("Pair your Android phone", el("p", `Open HandsetBridge on Android and tap “Scan pairing QR code”. Check the gateway address, then tap “Pair phone”. Single use, expires ${time(result.expires_at)}.`),
      qrImage(result.qr, "Phone pairing QR code"), el("small", "Or paste this code into HandsetBridge with the gateway address."),
      el("output", result.code), group("actions", copy(result.link, "Copy link"), copy(result.code, "Copy code"),
        button("Done", async () => { dismiss(); await refresh(); }, "primary")));
    await refresh();
  });
  dialog("Pair phone", el("p", "Install the HandsetBridge app on the phone first. The pairing code is valid for 10 minutes."), form);
}
function rename(phone) {
  const form = el("form");
  const name = field(form, "name", "Phone name", "text", phone.name);
  name.maxLength = 80;
  submit(form, "Save name", async () => {
    await call("rename", {id: phone.device_id, name: name.value});
    dismiss();
    await refresh();
  });
  dialog("Rename phone", form);
}
function scopeText(app, phone) {
  if (app.all_phones) return "All SIMs";
  return app.scope.filter(t => t.device_id === phone.device_id).map(t => {
    if (!t.sim_id) return "All SIMs";
    const sim = phone.sims?.find(s => s.sim_id === t.sim_id);
    return sim ? simName(sim) : `Unavailable SIM ${t.sim_id}`;
  }).join(", ");
}
function phoneRecord(phone) {
  const apps = appsFor(phone);
  const usable = eligible(phone);
  const sims = phone.sims || [];
  const detail = group("detail", facts([
    ["Device ID", el("code", phone.device_id)], ["Android app", phone.app_version || "Not reported"],
    ["Sync state", phone.sync_state], ["Last sync", time(phone.last_sync_at)],
    ["Contact edits", !phone.online ? "Unknown while offline" : phone.contact_edits_enabled ? "Allowed on the phone" : "Off on the phone"]
  ]), el("h3", "SIM inventory"));
  if (!sims.length) detail.append(el("p", "No SIM reported. Check the SIM permission on the phone."));
  for (const sim of sims) {
    detail.append(group("route", el("strong", simName(sim)), el("code", sim.sim_id), el("span", sim.carrier)));
  }
  detail.append(el("h3", "App permissions"));
  if (!apps.length) detail.append(el("p", "No active app has access to this phone."));
  for (const app of apps) {
    detail.append(group("route", el("strong", app.name), group("", el("span", scopeText(app, phone)), el("small", permissions(app))),
      button("Edit access", () => editApp(app), "link")));
  }
  if (phone.sync_state === "revoked") {
    detail.append(el("p", "This registration can no longer connect. Revoking a phone does not erase previously synced history."));
  } else {
    const controls = group("actions");
    if (usable) controls.append(button("Add app", () => editApp(null, phone)), button("Rename", () => rename(phone)));
    controls.append(button("Revoke phone", () => confirmAction("Revoke phone?", `Disconnect ${phone.name} permanently and cancel queued sends. Synced history is retained. Reconnecting requires a new pairing code.`, "Revoke phone", "revoke-phone", {id: phone.device_id}), "danger"));
    detail.append(controls);
  }
  const connection = !usable ? status(phone.sync_state === "revoked" ? "Revoked" : "Re-pair required", "warn")
    : phone.online ? status("Online", "good") : status("Offline");
  return record("phones", phone.device_id, [
    group("", el("strong", phone.name), el("small", count(sims.filter(s => s.active).length, "active SIM"))),
    connection, cell("Last seen", time(state.last_seen[phone.device_id])),
    cell("Remote sending", usable && phone.sending_enabled ? "Enabled" : "Disabled"), cell("Access", count(apps.length, "app"))
  ], detail);
}
function phonesPage() {
  const phones = state.phones;
  const summary = `${phones.filter(p => p.online).length} of ${phones.filter(eligible).length} online. Select a phone to manage app access.`;
  view.append(group("title", intro("Phones", phones.length ? summary : "Connect Android phones to your gateway."),
    group("row", button("Refresh", () => refresh()), ...(phones.length ? [button("Pair phone", pairPhone, "primary")] : []))));
  if (phones.length) {
    const rows = list("phones", ["Phone", "Connection", "Last seen", "Remote sending", "Access"]);
    rows.append(...phones.map(phoneRecord));
    view.append(rows);
  } else {
    view.append(group("empty", el("h2", "Pair your first phone"), el("p", "Create a one-time QR code for the Android app. You control remote sending on the phone."), button("Pair phone", pairPhone, "primary")));
  }
  if (state.pending_codes) {
    view.append(group("panel row", el("strong", count(state.pending_codes, "unused pairing code")),
      button("Cancel unused codes", () => confirmAction("Cancel unused codes?", "Phones that have already paired will stay connected.", "Cancel codes", "cancel-pairing"), "danger")));
  }
}
function checkbox(parent, text, checked) {
  const label = el("label", "", "check");
  const input = el("input");
  input.type = "checkbox";
  input.checked = !!checked;
  label.append(input, text);
  parent.append(label);
  return input;
}
function editApp(app, selected) {
  const form = el("form");
  const name = field(form, "name", "App name", "text", app?.name || "");
  name.maxLength = 80;
  name.readOnly = !!app;
  const actions = el("fieldset");
  actions.append(el("legend", "App permissions"));
  if (app && state.webhooks?.[app.key_id]) {
    actions.append(el("small", "These permissions also control webhook data. Changing permissions or phone access clears pending webhook deliveries."));
  }
  const meta = checkbox(actions, "List phones and message metadata", app ? app.grants.includes("metadata") : true);
  const bodies = checkbox(actions, "Read and search message content", app?.grants.includes("bodies"));
  const send = checkbox(actions, "Request sends and track their status", app?.grants.includes("send"));
  const contacts = checkbox(actions, "Read contacts shared from the phone, show names on messages, and send by contact name", app?.grants.includes("contacts"));
  const contactsWrite = checkbox(actions, "Change contacts and add new ones (never delete). The phone must also allow contact edits", app?.grants.includes("contacts_write"));
  contacts.onchange = () => {
    contactsWrite.disabled = !contacts.checked;
    if (!contacts.checked) contactsWrite.checked = false;
  };
  contacts.onchange();
  const targets = el("fieldset");
  targets.append(el("legend", "Phone access"));
  const all = checkbox(targets, "All current and future phones and SIMs", app?.all_phones);
  const choices = el("div");
  const options = [];
  for (const phone of state.phones.filter(eligible)) {
    const block = el("div", "", "choice");
    const includes = sim => app?.scope?.some(t => t.device_id === phone.device_id && (t.sim_id || "") === sim);
    const device = checkbox(block, `${phone.name} · all SIMs`, includes("") || selected === phone);
    block.append(el("small", phone.device_id));
    options.push([device, {device_id: phone.device_id}]);
    const sims = (phone.sims || []).map(sim => {
      const input = checkbox(block, `${simName(sim)} · ${sim.sim_id.slice(-6)}`, includes(sim.sim_id));
      options.push([input, {device_id: phone.device_id, sim_id: sim.sim_id}]);
      return input;
    });
    device.onchange = () => sims.forEach(input => input.disabled = device.checked);
    device.onchange();
    choices.append(block);
  }
  if (!options.length) choices.append(el("p", "Pair a phone first to restrict access to individual phones or SIMs."));
  targets.append(choices, el("small", "Whole-phone access includes future SIMs and history with no known SIM. Individual SIM access excludes both."));
  form.append(actions, targets);
  all.onchange = () => choices.hidden = all.checked;
  all.onchange();
  meta.onchange = () => {
    bodies.disabled = !meta.checked;
    if (!meta.checked) bodies.checked = false;
  };
  meta.onchange();
  const cap = field(form, "limit", "App sends per hour", "number", app?.max_per_hour || "");
  Object.assign(cap, {required: false, min: 1, max: state.max_per_hour, placeholder: `Use gateway limit (${state.max_per_hour})`});
  send.onchange = () => {
    cap.disabled = !send.checked;
    cap.parentElement.hidden = !send.checked;
  };
  send.onchange();
  const expiry = field(form, "expiry", "Expires (local time, optional)", "datetime-local");
  expiry.required = false;
  if (app?.expires_at) {
    const date = new Date(app.expires_at);
    expiry.value = new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
  }
  const originalExpiry = expiry.value;
  submit(form, app ? "Save access" : "Create API key", async () => {
    if (!meta.checked && !send.checked && !contacts.checked) throw new Error("Select at least one permission.");
    const scope = all.checked ? [] : options.filter(([input]) => input.checked && !input.disabled).map(([, target]) => target);
    if (!all.checked && !scope.length) throw new Error("Select at least one phone or SIM.");
    const result = await call("save-app", {
      key_id: app?.key_id || "", name: name.value, scope, all_phones: all.checked,
      grants: [meta.checked && "metadata", bodies.checked && "bodies", send.checked && "send", contacts.checked && "contacts", contactsWrite.checked && "contacts_write"].filter(Boolean),
      expires_at: expiry.value === originalExpiry ? app?.expires_at || "" : expiry.value ? new Date(expiry.value).toISOString() : "",
      max_per_hour: send.checked ? Number(cap.value) : 0
    });
    dismiss();
    if (result.token) showKey(result.token);
    else announce("App permissions saved.");
    await refresh();
  });
  dialog(app ? "Edit app access" : "Add app", form);
}
function editWebhook(app, hook) {
  const form = el("form");
  const url = field(form, "url", "Receiver HTTPS URL", "url");
  Object.assign(url, {placeholder: "https://app.example.com/hooks/sms", maxLength: 2048, autocomplete: "off"});
  const privateNetwork = checkbox(form, "Approve a private HTTPS receiver", !!hook?.private_ip);
  const ip = field(form, "private_ip", "Exact private IP address", "text", hook?.private_ip || "");
  const hint = el("small", "The hostname must resolve only to this IP. The gateway still verifies the HTTPS certificate.");
  form.append(hint);
  privateNetwork.onchange = () => ip.disabled = ip.parentElement.hidden = hint.hidden = !privateNetwork.checked;
  privateNetwork.onchange();
  const events = el("fieldset");
  events.append(el("legend", "Events for this app"));
  const canRead = app.grants.includes("metadata");
  const canSend = app.grants.includes("send");
  const incoming = checkbox(events, "Incoming messages", canRead && (hook?.incoming ?? true));
  const statuses = checkbox(events, "Status changes for this app’s sends", canSend && (hook?.statuses ?? true));
  incoming.disabled = !canRead;
  statuses.disabled = !canSend;
  events.append(el("small", "Only new events for authorized phones and SIMs. Edit app access to change available events."));
  form.append(events, el("p", app.grants.includes("bodies")
    ? "This receiver will get phone numbers and SMS text, including any verification codes. Only use a receiver you trust."
    : canRead ? "This receiver will get phone numbers but not SMS text."
      : "Send status reports will not include phone numbers or SMS text."));
  if (hook) form.append(el("p", "Replacing the webhook discards pending deliveries and generates a new signing secret."));
  submit(form, hook ? "Replace webhook" : "Add webhook", async () => {
    if (!incoming.checked && !statuses.checked) throw new Error("Select at least one event.");
    if (privateNetwork.checked && !ip.value.trim()) throw new Error("Enter the exact private IP address.");
    const {secret} = await call("save-webhook", {
      key_id: app.key_id, url: url.value.trim(), private_ip: privateNetwork.checked ? ip.value.trim() : "",
      incoming: incoming.checked, statuses: statuses.checked
    });
    dialog("Save the signing secret",
      el("p", "Use this secret to verify webhook signatures. It’s shown only once and is different from the API key."),
      el("output", secret), group("actions", copy(secret, "Copy signing secret"), button("Done", dismiss, "primary")));
    await refresh();
  });
  dialog(`${hook ? "Replace" : "Add"} webhook for ${app.name}`, form);
}
function webhookSection(app) {
  const hook = state.webhooks?.[app.key_id];
  const section = group("", el("h3", "Webhook"));
  if (!hook) {
    section.append(el("p", "Notify this app when a text arrives or a send changes status."),
      button("Add webhook", () => editWebhook(app), "link"));
    return section;
  }
  const events = [hook.incoming && "Incoming SMS", hook.statuses && "Send status"].filter(Boolean);
  const result = hook.last_at ? `${hook.last_result} · ${time(hook.last_at * 1000)}` : "No attempts yet";
  section.append(el("p", `${hook.host}${hook.private_ip ? ` (${hook.private_ip})` : ""} · ${events.join(", ")}`),
    el("p", `Last attempt: ${result}. ${hook.pending} pending, ${hook.failed} failed.`));
  if ((hook.incoming && !app.grants.includes("metadata")) || (hook.statuses && !app.grants.includes("send"))) {
    section.append(el("p", "Events without matching app permissions are paused."));
  }
  section.append(group("actions",
    button("Send test event", async () => {
      await call("test-webhook", {id: app.key_id});
      await refresh();
      announce("Test queued. Refresh to see the result. No SMS was sent.");
    }),
    button("Replace webhook", () => editWebhook(app, hook)),
    button("Remove webhook", () => confirmAction("Remove webhook?",
      "Stop notifications and discard pending deliveries. The app keeps its API and MCP access.",
      "Remove webhook", "remove-webhook", {id: app.key_id}), "danger")));
  return section;
}
function appRecord(app) {
  const detail = group("detail", facts([
    ["Key ID", el("code", app.key_id)], ["Expires", time(app.expires_at)],
    ["Sends per hour", app.grants.includes("send") ? String(app.max_per_hour || state.max_per_hour) : "Not permitted"]
  ]), el("h3", "Phone permissions"));
  if (app.all_phones) detail.append(el("p", "Includes all current and future phones and SIMs."));
  const phones = state.phones.filter(p => app.all_phones || app.scope?.some(t => t.device_id === p.device_id));
  for (const phone of phones) {
    detail.append(group("route", el("strong", phone.name), el("span", scopeText(app, phone)),
      button("View phone", () => { location.hash = `phones/${encodeURIComponent(phone.device_id)}`; }, "link")));
  }
  if (active(app)) {
    const appSetting = el("label", "", "check");
    const appToggle = el("input");
    appToggle.type = "checkbox";
    appToggle.checked = app.mcp_apps_enabled;
    appToggle.setAttribute("aria-label", "Enable the MCP Apps conversation excerpt for this app");
    appToggle.onchange = () => {
      const enabled = appToggle.checked;
      run(appToggle, async () => {
        try {
          await call("set-mcp-apps", {id: app.key_id, enabled});
          await refresh();
          announce(enabled ? "MCP Apps UI enabled for this app." : "MCP Apps UI disabled for this app.");
        } catch (error) {
          appToggle.checked = !enabled;
          throw error;
        }
      });
    };
    appSetting.append(appToggle, el("span", "Enable MCP Apps conversation excerpt"));
    detail.append(group("actions", appSetting),
      el("small", "Applies to every API key for this app. Standard MCP search results remain available."));
    detail.append(group("actions", button("Edit access", () => editApp(app), "primary"),
      button("Rotate key", () => confirmAction("Rotate API key?", `The old key for ${app.name} will stop working immediately. Update the app with the new key.`, "Rotate key", "rotate", {id: app.key_id})),
      button("Revoke key", () => confirmAction("Revoke API key?", `${app.name} will lose API, MCP and webhook access with this key. This cannot be undone.`, "Revoke key", "revoke-app", {id: app.key_id}), "danger")),
      webhookSection(app));
  }
  return record("apps", app.key_id, [
    group("", el("strong", app.name), el("small", app.key_id)),
    active(app) ? status("Active", "good") : status(app.revoked ? "Revoked" : "Expired", "warn"),
    cell("Permissions", permissions(app)), cell("Access", app.all_phones ? "All phones" : count(phones.length, "phone")),
    cell("MCP Apps UI", app.mcp_apps_enabled ? "Enabled" : "Off"),
    cell("Expires", app.expires_at ? new Date(app.expires_at).toLocaleDateString() : "Never")
  ], detail);
}
function appsPage() {
  view.append(group("title", intro("Apps", "Manage access to the JSON API, MCP and webhooks. Open an app to configure its receiver."),
    group("row", button("Refresh", () => refresh()), button("Add app", () => editApp(), "primary"))));
  if (state.apps.length) {
    const rows = list("apps", ["App and key ID", "Key status", "Permissions", "Access", "MCP Apps UI", "Expires"]);
    rows.append(...state.apps.map(appRecord));
    view.append(rows);
  } else {
    view.append(group("empty", el("h2", "No apps yet"), el("p", "Add an app to choose permissions, link phones and issue its first API key.")));
  }
  const panel = group("panel", el("h2", "Connect your app"));
  if (state.origin) {
    panel.append(el("p", "Use the API key as a bearer token in the Authorization header."));
    for (const [label, path] of [["JSON API base", "/api/v1/"], ["MCP endpoint", "/mcp"]]) {
      panel.append(group("route", el("strong", label), el("code", state.origin + path), copy(state.origin + path, "Copy")));
    }
  } else {
    panel.append(el("p", "Set the gateway address in Settings to see your connection URLs."), button("Open settings", () => location.hash = "settings", "link"));
  }
  view.append(panel);
}
const fieldNames = {given_name: "First name", family_name: "Last name", nickname: "Nickname", organization: "Company", job_title: "Job title"};
function editChanges(edit) {
  const changes = edit.changes || {};
  const parts = edit.kind === "create" ? ["New contact"] : [];
  for (const [field, value] of Object.entries(changes.set || {})) {
    if (edit.kind === "create") continue;
    const before = changes.previous?.[field];
    parts.push(value ? `${fieldNames[field]}: ${before ? `${before} → ` : ""}${value}` : `${fieldNames[field]} cleared`);
  }
  for (const number of changes.add_numbers || []) parts.push(`Added ${number.number}`);
  for (const number of changes.remove_numbers || []) parts.push(`Removed ${number}`);
  for (const email of changes.add_emails || []) parts.push(`Added ${email.address}`);
  for (const email of changes.remove_emails || []) parts.push(`Removed ${email}`);
  return parts.join(" · ");
}
const editStates = {
  dispatched: ["Waiting for phone"], applied: ["Applied", "good"], failed: ["Failed", "warn"],
  expired: ["Expired", "warn"], "outcome-unknown": ["Unconfirmed", "warn"]
};
function auditPage() {
  view.append(group("title", intro("Audit log", "The 200 most recent management events and contact edits. Times are shown in your local time zone."), button("Refresh", () => refresh())));
  const rows = list("audit", ["Time", "Event", "Device or key ID"]);
  for (const event of state.events || []) {
    rows.append(group("grid audit", el("span", time(event.at)), el("strong", event.action), el("code", event.target || "Gateway")));
  }
  view.append(rows);
  const edits = state.contact_edits || [];
  if (!edits.length) {
    view.append(group("panel", el("h2", "Contact edits"), el("p", "No app has asked a phone to change its contacts.")));
    return;
  }
  view.append(group("section", el("h2", "Contact edits"),
    el("p", "The 200 most recent changes apps asked a phone to make to its contacts. Contacts are never deleted.")));
  const editRows = list("edits", ["Time", "App", "Contact", "Change", "Result"]);
  for (const edit of edits) {
    const [label, tone] = editStates[edit.state] || [edit.state];
    const result = group("", status(label, tone));
    if (edit.reason) result.append(el("small", edit.reason));
    editRows.append(group("grid edits", cell("Time", time(edit.created_at)), cell("App", edit.app),
      cell("Contact", edit.contact_name), cell("Change", editChanges(edit)), result));
  }
  view.append(editRows);
}
function settingsPage() {
  const settings = el("form", "", "panel");
  settings.append(el("h2", "Gateway address"), el("p", "Used for new pairing links and app connection details. It does not change the server listeners."));
  const origin = originField(settings);
  submit(settings, "Save address", async () => {
    await call("settings", {origin: origin.value});
    await refresh();
    announce("Gateway address saved.");
  });
  const owner = group("panel", el("h2", "Owner security"), el("strong", "Password and authenticator required"),
    el("p", `This session ends ${time(state.session_until * 1000)}. Signing in elsewhere ends it immediately.`),
    button("Change password", () => {
      const form = el("form");
      factors(form);
      const password = field(form, "new_password", "New password (12 characters minimum)", "password");
      Object.assign(password, {autocomplete: "new-password", minLength: 12});
      submit(form, "Change password", async () => {
        await call("password", Object.fromEntries(new FormData(form)));
        dismiss();
        await refresh();
        announce("Password changed.");
      });
      dialog("Change password", el("p", "Use a fresh code from your authenticator."), form);
    }, "link"),
    el("h3", "Lost your authenticator?"), el("p", "Run setup-admin --reset-mfa on the gateway to invalidate both factors and enroll again."),
    el("h3", "Gateway send budget"), el("p", `${state.max_per_hour} per hour across all apps. Set lower limits on individual apps. Phone limits still apply.`));
  view.append(group("title", intro("Settings", "Manage the gateway and owner sign-in.")), group("split", settings, owner));
}

function render() {
  if (!state) return;
  const [page, target] = location.hash.slice(1).split("/");
  const pages = {phones: phonesPage, apps: appsPage, audit: auditPage, settings: settingsPage};
  const section = Object.hasOwn(pages, page) ? page : "phones";
  document.title = `${section === "audit" ? "Audit log" : section[0].toUpperCase() + section.slice(1)} | HandsetBridge`;
  nav.hidden = logout.hidden = false;
  for (const a of nav.children) {
    if (a.hash === `#${section}`) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
  view.replaceChildren();
  pages[section]();
  for (const row of view.querySelectorAll("details")) {
    if (encodeURIComponent(row.dataset.id) === target) row.open = true;
  }
  view.setAttribute("aria-busy", "false");
}
let generation = 0;
async function refresh(background = false) {
  const current = ++generation;
  const data = await call("state");
  if (current !== generation || (background && !watchPhones())) return;
  const open = [...view.querySelectorAll("details[open]")].map(d => d.dataset.id);
  state = {...data, phones: data.phones || [], apps: data.apps || []};
  for (const app of state.apps) app.grants ??= [];
  clearTimeout(expiryTimer);
  expiryTimer = setTimeout(() => { signIn(); announce("Your session ended."); }, Math.max(0, state.session_until * 1000 - Date.now()));
  render();
  for (const row of view.querySelectorAll("details")) {
    if (open.includes(row.dataset.id)) row.open = true;
  }
}
function watchPhones() {
  return state && !document.hidden && !modal.open && !view.contains(document.activeElement)
    && !window.getSelection()?.toString() && nav.querySelector("[aria-current]")?.hash === "#phones";
}
setInterval(() => {
  if (watchPhones()) refresh(true).catch(showError);
}, 15000);
window.onhashchange = () => {
  if (state) { dismiss(); clearErrors(); announce(""); render(); }
};
logout.onclick = () => run(logout, async () => {
  await call("logout");
  signIn();
});
window.addEventListener("pageshow", event => { if (event.persisted) location.reload(); });
refresh().catch(error => {
  if (view.getAttribute("aria-busy") === "true") {
    signIn();
    showError(error);
  }
});
