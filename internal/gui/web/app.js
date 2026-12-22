"use strict";

const token = location.hash.slice(1);
const $ = (id) => document.getElementById(id);
let info = null;
let state = null;
let settingsDirty = false;
function setDirty(v) {
  settingsDirty = v;
  $("saveBar").classList.toggle("hidden", !v);
}
let prevTraffic = null;
let logNext = 0;

// --- API ---------------------------------------------------------------------

// Android: the page talks to nevio through a JavaScript bridge, in process
// (there is no local HTTP server another app could find).
const bridge = window.NevioAndroid;
let bridgeSeq = 0;
const bridgePending = {};
window.__nevioReply = (id, json) => {
  const done = bridgePending[id];
  delete bridgePending[id];
  if (done) done(json);
};
function bridgeCall(method, path, body) {
  return new Promise((resolve) => {
    const id = ++bridgeSeq;
    bridgePending[id] = resolve;
    bridge.call(id, method, path, body);
  });
}

async function copyText(text) {
  if (bridge) { bridge.copy(text); return; }
  await navigator.clipboard.writeText(text);
}
async function pasteText() {
  if (bridge) return bridge.paste();
  return navigator.clipboard.readText();
}

async function api(path, body) {
  if (bridge) {
    const env = JSON.parse(await bridgeCall(body === undefined ? "GET" : "POST", "/api/" + path, body === undefined ? "" : JSON.stringify(body)));
    if (env.status >= 400) {
      const e = new Error((env.body && env.body.error) || "Что-то пошло не так (код " + env.status + ")");
      e.code = env.body && env.body.code;
      throw e;
    }
    return env.body;
  }
  const opts = { method: body === undefined ? "GET" : "POST", headers: { "X-Cypher-Token": token } };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const r = await fetch("/api/" + path, opts).catch(() => {
    const e = new Error("Программа nevio закрыта или не отвечает");
    e.code = "offline";
    throw e;
  });
  const data = await r.json().catch(() => ({}));
  if (!r.ok) {
    const e = new Error(data.error || "Что-то пошло не так (код " + r.status + ")");
    e.code = data.code;
    throw e;
  }
  return data;
}

// --- helpers -------------------------------------------------------------------

function el(tag, attrs = {}, ...children) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === "class") n.className = v;
    else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
    else if (typeof v === "boolean") n[k] = v;
    else n.setAttribute(k, v);
  }
  for (const c of children) if (c != null) n.append(c);
  return n;
}

const ICONS = {
  more: '<path d="M11 4.500v.01M11 11v.01M11 17.500v.01" stroke-width="3.400"/>',
  remove: '<path d="M5.500 5.500l11 11M16.500 5.500l-11 11"/>',
};
function iconButton(icon, label, onclick, key) {
  const b = el("button", { class: "icon-btn", title: label, "aria-label": label, onclick });
  if (key) b.dataset.key = key;
  b.innerHTML = '<svg viewBox="0 0 22 22" aria-hidden="true">' + ICONS[icon] + "</svg>";
  return b;
}

function bytes(n) {
  const u = ["Б", "КБ", "МБ", "ГБ", "ТБ"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 ? Math.round(n) : n.toFixed(n < 10 ? 1 : 0)).toString().replace(".", ",") + " " + u[i];
}

function duration(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
  const ss = String(s % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${ss}` : `${m}:${ss}`;
}

// plural(5, "сервер", "сервера", "серверов") → "5 серверов".
function plural(n, one, few, many) {
  const n10 = n % 10, n100 = n % 100;
  const word = n10 === 1 && n100 !== 11 ? one : n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14) ? few : many;
  return n + " " + word;
}

function ago(iso) {
  const t = Date.parse(iso);
  if (!t || t < 0) return "никогда";
  const m = Math.round((Date.now() - t) / 60000);
  if (m < 1) return "только что";
  if (m < 60) return m + " мин назад";
  const h = Math.round(m / 60);
  if (h < 24) return h + " ч назад";
  const d = Math.round(h / 24);
  if (d === 1) return "вчера";
  return plural(d, "день", "дня", "дней") + " назад";
}

// Go errors start with a lowercase letter; on screen a sentence should not.
function sentence(text) {
  text = String(text || "").trim();
  return text ? text[0].toUpperCase() + text.slice(1) : text;
}

let toastTimer;
function toast(msg, isErr) {
  const t = $("toast");
  t.textContent = isErr ? sentence(msg) : msg;
  t.className = "toast";
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add("hidden"), isErr ? 6000 : 2500);
}

function pingBadge(ms) {
  if (ms === undefined) return el("span", { class: "ping" });
  if (ms < 0) return el("span", { class: "ping bad" }, "нет связи");
  return el("span", { class: "ping" + (ms >= 300 ? " slow" : "") }, ms < 1 ? "<1 мс" : ms + " мс");
}

// option is one line of a sheet: a big rounded button.
function option(name, note, attrs = {}) {
  const { selected, ...rest } = attrs;
  const b = el("button", { class: "opt" + (selected ? " sel" : ""), ...rest },
    el("span", {}, el("span", { class: "opt-name" }, name), note ? el("small", {}, note) : null));
  if (selected !== undefined) b.setAttribute("aria-pressed", String(selected));
  return b;
}

// ask shows an in-app confirmation instead of the browser's confirm(): the
// native dialog looks foreign in WebView2, and Android's WebView without a
// WebChromeClient answers "no" to it silently. The answer is true, false, or
// null when the question was dismissed.
let dismissDialog = null;
function ask(title, text, { ok = "Удалить", cancel = "Отмена", danger = true } = {}) {
  return new Promise((resolve) => {
    const d = $("dialog"), before = document.activeElement;
    $("dialogTitle").textContent = title;
    $("dialogText").textContent = text;
    $("dialogOk").textContent = ok;
    $("dialogOk").className = "btn " + (danger ? "danger" : "primary");
    $("dialogCancel").textContent = cancel;
    const done = (answer) => {
      d.classList.add("hidden");
      d.onclick = $("dialogOk").onclick = $("dialogCancel").onclick = dismissDialog = null;
      before?.focus();
      resolve(answer);
    };
    $("dialogOk").onclick = () => done(true);
    $("dialogCancel").onclick = () => done(false);
    dismissDialog = () => done(null);
    d.onclick = (e) => { if (e.target === d) done(null); };
    d.classList.remove("hidden");
    $("dialogCancel").focus();
  });
}

async function busy(btn, fn) {
  btn.disabled = true;
  try { await fn(); } catch (e) { handleError(e); } finally { btn.disabled = false; }
}

function handleError(e) {
  // "canceled": a newer click replaced this one. "need_elevation" stays in
  // the state, and the home screen explains it.
  if (e.code === "canceled") return;
  if (e.code === "need_elevation") { closeSheets(); show("home"); refresh(); return; }
  toast(e.message, true);
}

// --- navigation ------------------------------------------------------------------

let view = "home";
function show(name) {
  view = name;
  document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === "view-" + name));
  if (name === "settings" && !settingsDirty) fillSettings();
  if (name === "logs") pollLogs(true);
  paintBars();
}

// Sheets open over the current screen; a sheet opened from another one
// returns to it.
const sheets = [];
let sheetOpener = null;
function showSheet() {
  const top = sheets[sheets.length - 1];
  $("sheets").classList.toggle("open", Boolean(top));
  $("page").inert = Boolean(top);
  if (top) {
    document.querySelectorAll(".sheet").forEach((x) => x.classList.toggle("active", x.id === "sheet-" + top));
    $("sheet-" + top).focus();
  } else sheetOpener?.focus();
  paintBars();
}
function openSheet(name) {
  if (!sheets.length) sheetOpener = document.activeElement;
  sheets.push(name);
  showSheet();
}
function closeSheet() { sheets.pop(); showSheet(); }
function closeSheets() { if (sheets.length) { sheets.length = 0; showSheet(); } }
$("sheets").addEventListener("click", (e) => { if (e.target === $("sheets")) closeSheets(); });

async function leaveSettings() {
  if (settingsDirty) {
    const save = await ask("Сохранить изменения?", "Вы поменяли настройки, но ещё не сохранили их.", { ok: "Сохранить", cancel: "Не сохранять", danger: false });
    if (save === null) return;
    if (save) {
      await busy($("saveBtn"), saveSettings);
      if (settingsDirty) return; // refused, the message says why
    }
    setDirty(false);
  }
  show("home");
}

// goBack undoes the last step: Escape, the back arrow and Android's back
// button all end up here. False means there is nothing left to close.
function goBack() {
  if (suggestFor) closeSuggest();
  else if (dismissDialog) dismissDialog();
  else if (!$("picker").classList.contains("hidden")) $("picker").classList.add("hidden");
  else if (sheets.length) closeSheet();
  else if (view === "logs") show("settings");
  else if (view === "settings") leaveSettings();
  else return false;
  return true;
}
window.nevioBack = goBack;
document.addEventListener("keydown", (e) => { if (e.key === "Escape" && goBack()) e.preventDefault(); });
document.querySelectorAll("[data-back]").forEach((b) => b.addEventListener("click", goBack));

// The title bar on Windows takes the colour of the top of the page, and the
// icons of Android's system bars turn dark over a light page.
let barsShown = "";
function paintBars() {
  const day = document.documentElement.classList.contains("day");
  const top = getComputedStyle(document.documentElement).getPropertyValue(view === "home" ? "--sky" : "--bg").trim();
  if (top + day === barsShown) return;
  barsShown = top + day;
  bridge?.lightBars(day);
  window.nevioBars?.(top, !day);
}

function openServers() {
  const any = (state?.data.profiles || []).length || (state?.data.subscriptions || []).length;
  openSheet(any ? "servers" : "add");
  if (!any) $("importText").focus();
}

$("settingsBtn").addEventListener("click", () => show("settings"));
$("logsBtn").addEventListener("click", () => show("logs"));
$("serverCard").addEventListener("click", openServers);
$("addBtn").addEventListener("click", () => { openSheet("add"); $("importText").focus(); });
$("modeCard").addEventListener("click", () => { renderModes(); openSheet("mode"); });
$("proxyInfo").addEventListener("click", () => { renderModes(); openSheet("mode"); });
$("routingCard").addEventListener("click", () => { renderRouting(); openSheet("routing"); });
$("ownRulesBtn").addEventListener("click", () => {
  closeSheets();
  show("settings");
  $("appsHead").scrollIntoView();
});

// --- home ----------------------------------------------------------------------------

let connecting = false; // a click on the tunnel that has no answer yet
let offline = false;    // the program behind this page does not answer

$("power").addEventListener("click", async () => {
  if (!state) return;
  if (connecting || state.status !== "stopped") {
    await api("disconnect", {}).catch(handleError);
    refresh();
    return;
  }
  if (!(state.data.profiles || []).length) { openServers(); return; }
  connecting = true;
  renderHome();
  try { await api("connect", {}); } catch (e) {
    if (e.code !== "canceled") await refresh(); // the error is in the state now
    if (!state.error) handleError(e);
  } finally { connecting = false; }
  refresh();
});

// change saves settings picked outside the settings screen, at once. The
// answer comes only after the reconnection; until then "wished" keeps the
// choice on the screen, whatever the polled state says.
const wished = {};
async function change(values) {
  Object.assign(wished, values);
  Object.assign(state.data.settings, values);
  renderHome();
  try { await api("settings", values); } catch (e) { handleError(e); }
  for (const key in values) if (wished[key] === values[key]) delete wished[key];
  await refresh();
}

$("elevateBtn").addEventListener("click", (e) => busy(e.target, () => api("elevate", {})));
$("stayProxyBtn").addEventListener("click", () => change({ mode: "proxy" }));

// The proxy or the VPN runs, but nothing gets through to the server.
const SERVER_PROBLEMS = {
  unreachable: ["Сервер не отвечает", "Проверьте интернет или выберите другой сервер. nevio продолжает попытки сам."],
  rejected: ["Сервер не принял ключ", "Возможно, доступ отозвали или ссылка устарела. Ещё так бывает, когда на устройстве сбито время."],
};

const MODES = {
  proxy: ["Прокси", "Браузер и программы, которые берут прокси из настроек Windows"],
  tun: ["Весь трафик", "Все программы на компьютере, включая игры"],
};

function renderModes() {
  const set = state.data.settings;
  $("modeList").replaceChildren(...Object.entries(MODES).map(([mode, [name, note]]) => option(name, note, {
    selected: mode === set.mode,
    onclick: () => {
      // On Android the proxy address appears right here, below the choice.
      const stay = info.mobile && mode === "proxy";
      if (!stay) closeSheets();
      if (mode === state.data.settings.mode) return;
      change({ mode });
      if (stay) renderModes();
    },
  })));
  if (info.mobile) renderProxyCard(set);
}

function renderRouting() {
  const set = state.data.settings;
  $("presetList").replaceChildren(...info.presets.map((p) => option(p.name, p.description, {
    selected: p.id === set.routing,
    onclick: () => {
      if (p.id !== "custom") closeSheets();
      if (p.id !== state.data.settings.routing) change({ routing: p.id });
      if (p.id === "custom") renderRouting(); // it has one more question
    },
  })));
  $("defaultBox").classList.toggle("hidden", set.routing !== "custom");
  $("defaultAction").value = set.defaultAction || "proxy";
}
$("defaultAction").addEventListener("change", () => change({ defaultAction: $("defaultAction").value }));

function renderHome() {
  const s = state, set = s.data.settings;
  const sel = (s.data.profiles || []).find((p) => p.id === s.data.selected);
  const status = connecting && s.status === "stopped" ? "connecting" : s.status;
  const on = status === "connected";
  const problem = on && SERVER_PROBLEMS[s.serverProblem];
  const works = on && !problem && !offline;
  const needRights = !offline && status !== "connecting" && s.errorCode === "need_elevation";

  let title = "Не подключено", note = sel ? "Нажмите на тоннель" : "Сначала добавьте сервер";
  if (offline) {
    [title, note] = ["nevio не отвечает", "Программа закрыта. Запустите её ещё раз, и эта страница оживёт сама."];
  } else if (status === "connecting") {
    [title, note] = ["Подключаюсь…", s.busy && s.busy !== "Подключаюсь…" ? s.busy : "Нажмите, чтобы отменить"];
  } else if (needRights) {
    [title, note] = ["Нужны права администратора", "Без них Windows не разрешит направить в VPN трафик всех программ."];
  } else if (problem) {
    [title, note] = problem;
  } else if (on) {
    [title, note] = ["Подключено", s.error ? sentence(s.error) : duration(Date.now() - Date.parse(s.since))];
  } else if (s.error) {
    [title, note] = ["Не получилось подключиться", sentence(s.error)];
  }

  const root = document.documentElement.classList;
  root.toggle("day", works);
  root.toggle("connecting", status === "connecting" && !offline);
  root.toggle("problem", Boolean(problem) || needRights || offline || (Boolean(s.error) && status === "stopped"));
  paintBars();

  if ($("statusText").textContent !== title) $("statusText").textContent = title; // read aloud on every change
  $("statusNote").textContent = note;
  $("power").setAttribute("aria-label", on ? "Отключить" : status === "connecting" ? "Отменить подключение" : sel ? "Подключить" : "Добавить сервер");
  $("rights").classList.toggle("hidden", !needRights);
  $("afNote").classList.toggle("hidden", !(works && s.antiFreeze));
  $("proxyInfo").classList.toggle("hidden", !(info.mobile && works && set.mode !== "tun"));
  renderTraffic(on && !problem);

  $("serverName").textContent = sel ? sel.name : "Добавить сервер";
  $("serverPing").replaceChildren(...(sel ? [pingBadge(s.pings[sel.id])] : []));
  $("modeName").textContent = (MODES[set.mode] || MODES.proxy)[0];
  $("routingName").textContent = (info.presets.find((p) => p.id === set.routing) || info.presets[0]).name;
}

function renderTraffic(show) {
  $("traffic").classList.toggle("hidden", !show);
  if (!show) return;
  const s = state, now = Date.now();
  if (!prevTraffic || prevTraffic.since !== s.since) prevTraffic = { up: s.up, down: s.down, t: now, since: s.since };
  const dt = (now - prevTraffic.t) / 1000;
  if (dt >= 0.9 || !$("upRate").textContent) {
    const rate = (a, b) => "Сейчас " + (dt ? bytes(Math.max(0, (a - b) / dt)) : "0 Б") + "/с";
    $("upRate").textContent = rate(s.up, prevTraffic.up);
    $("downRate").textContent = rate(s.down, prevTraffic.down);
    prevTraffic = { up: s.up, down: s.down, t: now, since: s.since };
  }
  $("upTotal").textContent = bytes(s.up);
  $("downTotal").textContent = bytes(s.down);
}

// --- Android ---------------------------------------------------------------------------

function proxyLink(set) {
  const q = new URLSearchParams({ server: "127.0.0.1", port: String(set.proxyPort), user: set.proxyUser, pass: set.proxyPass });
  return "tg://socks?" + q.toString();
}

function renderProxyCard(set) {
  const show = set.mode !== "tun";
  $("proxyCard").classList.toggle("hidden", !show);
  if (!show) return;
  $("proxyAddr").textContent = `127.0.0.1:${set.proxyPort}, логин ${set.proxyUser}, пароль ${set.proxyPass}`;
  $("proxyTg").href = proxyLink(set);
}

$("proxyCopy").addEventListener("click", async () => {
  const set = state.data.settings;
  await copyText(`socks5://${set.proxyUser}:${set.proxyPass}@127.0.0.1:${set.proxyPort}`).catch(() => {});
  toast("Адрес прокси скопирован");
});

$("ruAppsShow").addEventListener("click", (e) => {
  e.preventDefault();
  const box = $("ruAppsList");
  box.textContent = info.russianApps.join(", ");
  box.classList.toggle("hidden");
});

let appLabels = {};
async function loadAppLabels() {
  const apps = await api("processes").catch(() => []);
  appLabels = Object.fromEntries(apps.map((a) => [a.name, a.label || a.name]));
  return apps;
}

function setupMobile() {
  for (const id of ["sysProxy", "socksPort", "httpPort", "autostart"]) {
    const item = $(id).closest(".item");
    if (item) item.classList.add("hidden");
  }
  $("stealthBox").classList.remove("hidden");
  MODES.proxy = ["Прокси", "Без VPN: только приложения, где указан прокси"];
  MODES.tun = ["VPN", "Все приложения, кроме исключённых в настройках"];
  $("appsHint").textContent = "Приложение «Мимо VPN» не видит VPN и ходит в интернет напрямую. Добавьте сюда банки и госприложения, которых нет в списке выше.";
  $("pickerSearch").placeholder = "Название или имя пакета";
  if (bridge) {
    $("disguise").value = bridge.icon();
    $("disguise").addEventListener("change", () => {
      bridge.setIcon($("disguise").value);
      toast("Значок изменён");
    });
  }
  loadAppLabels();
}

// --- servers ---------------------------------------------------------------------------

$("importBtn").addEventListener("click", (e) => busy(e.target, async () => {
  const text = $("importText").value.trim();
  if (!text) return;
  const r = await api("import", { text });
  $("importText").value = "";
  toast(r.added === 1 ? "Сервер добавлен" : "Добавлено " + plural(r.added, "сервер", "сервера", "серверов"));
  closeSheets();
  await refresh();
}));

$("pasteBtn").addEventListener("click", async () => {
  try {
    $("importText").value = await pasteText();
  } catch {
    $("importText").focus();
    toast("Не получилось прочитать буфер обмена. Вставьте ссылку в поле вручную (Ctrl+V)");
  }
});

$("pingBtn").addEventListener("click", (e) => busy(e.target, async () => {
  await api("ping", {});
  await refresh();
}));

// openMenu lists what can be done with a server or a subscription.
function openMenu(title, text, ...items) {
  $("menuTitle").textContent = title;
  $("menuText").textContent = text;
  $("menuList").replaceChildren(...items);
  openSheet("menu");
}

function serverMenu(p) {
  openMenu(p.name, p.server + (p.exitKey && p.exitPublicKey ? ", через ретранслятор" : ""),
    option("Скопировать ссылку", "В ней ваш ключ, не публикуйте её", {
      onclick: async () => {
        try {
          const r = await api("profile/share", { id: p.id });
          await copyText(r.link);
          closeSheet();
          toast("Ссылка скопирована");
        } catch (err) { handleError(err); }
      },
    }),
    p.subId ? null : option("Удалить сервер", "", {
      class: "opt warn",
      onclick: async () => {
        if (!await ask(`Удалить «${p.name}»?`, "Чтобы вернуть сервер, понадобится его ссылка cypher://.")) return;
        closeSheet();
        await api("profile/delete", { id: p.id }).catch(handleError);
        refresh();
      },
    }));
}

function subscriptionMenu(sub, name) {
  openMenu(name, sub.error ? "Не обновилась. " + sentence(sub.error) : "Обновлена " + ago(sub.updated),
    option("Обновить", "Серверы скачаются заново", {
      onclick: (e) => busy(e.currentTarget, async () => {
        try {
          const r = await api("subscription/refresh", { id: sub.id });
          toast("Подписка обновлена, в ней " + plural(r.profiles, "сервер", "сервера", "серверов"));
        } finally { closeSheet(); await refresh(); }
      }),
    }),
    option("Удалить подписку", "", {
      class: "opt warn",
      onclick: async () => {
        if (!await ask(`Удалить подписку «${name}»?`, "Её серверы тоже исчезнут из списка.")) return;
        closeSheet();
        await api("subscription/delete", { id: sub.id }).catch(handleError);
        refresh();
      },
    }));
}

function serverRow(p) {
  const selected = p.id === state.data.selected;
  const relay = p.exitKey && p.exitPublicKey;
  const pick = el("button", {
    class: "srv-pick", "aria-pressed": String(selected),
    onclick: async () => {
      closeSheets();
      if (selected) return;
      try { await api("select", { id: p.id }); } catch (e) { handleError(e); }
      refresh();
    },
  }, el("span", {}, el("span", { class: "opt-name" }, p.name), relay ? el("small", {}, "через ретранслятор") : null),
    pingBadge(state.pings[p.id]));
  pick.dataset.key = "pick-" + p.id;
  return el("div", { class: "opt srv" + (selected ? " sel" : "") }, pick,
    iconButton("more", `Что сделать с «${p.name}»`, () => serverMenu(p), "more-" + p.id));
}

// The list is rebuilt only when something in it changed: rebuilding it on
// every poll swallowed clicks and took the keyboard focus away.
let serversShown = "";
function renderServers() {
  const profiles = state.data.profiles || [];
  const subs = state.data.subscriptions || [];
  const shown = JSON.stringify([profiles, subs, state.data.selected, state.pings]);
  if (shown === serversShown) return;
  serversShown = shown;

  const nodes = profiles.filter((p) => !p.subId).map(serverRow);
  for (const sub of subs) {
    const name = sub.name || "Подписка";
    nodes.push(el("div", { class: "group-head" },
      el("div", { class: sub.error ? "err" : "" }, name + (sub.error ? ", не обновилась" : "")),
      iconButton("more", `Что сделать с подпиской «${name}»`, () => subscriptionMenu(sub, name), "sub-" + sub.id)),
      ...profiles.filter((p) => p.subId === sub.id).map(serverRow));
  }

  const focused = document.activeElement?.dataset?.key;
  $("serverList").replaceChildren(...nodes);
  if (focused) $("serverList").querySelector(`[data-key="${focused}"]`)?.focus();
  // The last server is gone: the sheet has nothing to show but "add".
  if (!nodes.length && sheets[sheets.length - 1] === "servers") closeSheets();
}

// --- settings ----------------------------------------------------------------------------

let draft = null;

const RULE_TYPES = [
  ["domain", "Домен", "example.com (и поддомены)"],
  ["geosite", "geosite", "google, youtube, category-ru"],
  ["ip", "IP / сеть", "1.2.3.4, 10.0.0.0/8"],
  ["geoip", "geoip", "ru, private, telegram"],
  ["port", "Порт", "443, 27015-27030"],
  ["keyword", "Слово в домене", "torrent"],
  ["full", "Точный домен", "www.example.com"],
];
const ACTIONS = [["proxy", "Через VPN"], ["direct", "Напрямую"], ["block", "Блокировать"]];

// --- geosite / geoip suggestions --------------------------------------------------

// Category names come from the downloaded geosite.dat / geoip.dat, so they
// always match the selected source.
let geoCats = null;
async function loadGeoCats() {
  if (geoCats) return geoCats;
  const c = await api("geo/categories").catch(() => ({ geosite: [], geoip: [] }));
  if (c.geosite.length && c.geoip.length) geoCats = c; // else not downloaded yet: ask again next time
  return c;
}

const SUGGEST_MIN = { geosite: 2, geoip: 1 }; // country codes have two letters
const SUGGEST_MAX = 40;
let suggestFor = null; // the input the list belongs to

function closeSuggest() {
  $("suggest").classList.add("hidden");
  suggestFor = null;
}

// The value being typed: the text after the last comma or space, without
// a "geosite:" / "geoip:" prefix.
function currentToken(input) {
  const v = input.value;
  const start = Math.max(v.lastIndexOf(","), v.lastIndexOf(" "), v.lastIndexOf(";")) + 1;
  let token = v.slice(start).trim();
  token = token.replace(/^(geosite|geoip):/i, "");
  return { start, token: token.toLowerCase() };
}

function matches(list, token) {
  const prefix = [], inside = [];
  for (const c of list) {
    if (c.startsWith(token)) prefix.push(c);
    else if (c.includes(token)) inside.push(c);
    if (prefix.length >= SUGGEST_MAX) break;
  }
  return prefix.concat(inside).slice(0, SUGGEST_MAX);
}

async function updateSuggest(input, kind) {
  const { token } = currentToken(input);
  const cats = await loadGeoCats();
  if (document.activeElement !== input) return; // the user has moved on
  const list = cats[kind] || [];
  const box = $("suggest");
  if (token.length < SUGGEST_MIN[kind]) {
    if (!list.length && token.length > 0) showSuggestNote(input, "Подсказки появятся, когда загрузятся базы geosite и geoip.");
    else closeSuggest();
    return;
  }
  const found = matches(list, token);
  if (!found.length) {
    showSuggestNote(input, list.length ? "Такой категории в выбранной базе нет" : "Подсказки появятся, когда загрузятся базы geosite и geoip.");
    return;
  }
  box.replaceChildren(...found.map((c, i) => {
    const item = el("div", { class: "sg-item" + (i === 0 ? " active" : ""), role: "option" }, highlight(c, token));
    item.addEventListener("mousedown", (e) => { e.preventDefault(); acceptSuggest(input, c); });
    return item;
  }));
  placeSuggest(input);
}

function highlight(text, token) {
  const i = text.indexOf(token);
  if (i < 0) return text;
  const frag = document.createDocumentFragment();
  frag.append(text.slice(0, i), el("b", {}, text.slice(i, i + token.length)), text.slice(i + token.length));
  return frag;
}

function showSuggestNote(input, text) {
  $("suggest").replaceChildren(el("div", { class: "sg-note" }, text));
  placeSuggest(input);
}

function placeSuggest(input) {
  const box = $("suggest");
  const r = input.getBoundingClientRect();
  const width = Math.max(r.width, 200);
  box.style.width = width + "px";
  box.style.left = Math.min(r.left, innerWidth - width - 8) + "px";
  box.classList.remove("hidden");
  // Above the field when there is no room below it.
  const below = r.bottom + 2 + box.offsetHeight <= innerHeight;
  box.style.top = (below ? r.bottom + 2 : Math.max(8, r.top - 2 - box.offsetHeight)) + "px";
  suggestFor = input;
}

function acceptSuggest(input, value) {
  const { start } = currentToken(input);
  let before = input.value.slice(0, start);
  if (before && !before.endsWith(" ")) before += " "; // "youtube," → "youtube, google"
  input.value = before + value;
  input.dispatchEvent(new Event("input"));
  closeSuggest();
  input.focus();
}

function attachSuggest(input, kind) {
  input.setAttribute("autocomplete", "off");
  input.addEventListener("input", () => updateSuggest(input, kind));
  input.addEventListener("focus", () => updateSuggest(input, kind));
  input.addEventListener("blur", () => setTimeout(() => { if (suggestFor === input) closeSuggest(); }, 100));
  input.addEventListener("keydown", (e) => {
    if (suggestFor !== input) return;
    const items = [...$("suggest").querySelectorAll(".sg-item")];
    if (!items.length) return;
    let i = items.findIndex((x) => x.classList.contains("active"));
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      items[i]?.classList.remove("active");
      i = (i + (e.key === "ArrowDown" ? 1 : items.length - 1)) % items.length;
      items[i].classList.add("active");
      items[i].scrollIntoView({ block: "nearest" });
    } else if (e.key === "Enter" || e.key === "Tab") {
      if (i >= 0) { e.preventDefault(); acceptSuggest(input, items[i].textContent); }
    }
  });
}

document.addEventListener("scroll", closeSuggest, true);
window.addEventListener("resize", closeSuggest);

function select(options, value, onchange) {
  const sel = el("select", {});
  for (const [v, label] of options) {
    const o = el("option", { value: v }, label);
    if (v === value) o.selected = true;
    sel.append(o);
  }
  sel.addEventListener("change", () => { onchange(sel.value); setDirty(true); });
  return sel;
}

function fillSettings() {
  if (!state) return;
  draft = structuredClone(state.data.settings);
  draft.userRules = draft.userRules || [];
  renderApps();
  renderRules();
  $("customRules").value = (draft.customRules && draft.customRules.length) ? JSON.stringify(draft.customRules, null, 2) : "";
  $("sysProxy").checked = draft.systemProxy;
  $("fingerprint").value = draft.fingerprint === "firefox" ? "" : (draft.fingerprint || "");
  $("antiFreeze").value = draft.antiFreeze || "";
  $("connMode").value = draft.single ? "single" : "";
  $("antiFreezeRate").value = String([20, 1000].includes(draft.antiFreezeRate) ? draft.antiFreezeRate : 0);
  $("socksPort").value = draft.socksPort;
  $("httpPort").value = draft.httpPort;
  renderGeo();
  $("autostart").checked = draft.autostart;
  $("autoConnect").checked = draft.autoConnect;
  $("logLevel").value = draft.logLevel || "info";
  if (info.mobile) {
    $("hideRuApps").checked = !!draft.hideRuApps;
    $("appScope").value = draft.appScope || "";
    $("proxyPort").value = draft.proxyPort;
  }
  $("about").textContent = `nevio ${info.version}. Данные лежат в ${info.dataDir}`;
  setDirty(false);
}

const APP_ACTIONS_MOBILE = [["direct", "Мимо VPN"], ["proxy", "Через VPN"]];

function renderApps() {
  const apps = draft.userRules.map((r, i) => [r, i]).filter(([r]) => r.type === "process");
  if (!apps.length) {
    $("appList").replaceChildren(el("p", { class: "empty" }, info.mobile
      ? "Можно пустить мимо VPN, например, банк, и он VPN не увидит."
      : "Можно пустить напрямую, например, dota2.exe, чтобы игра шла без VPN."));
    return;
  }
  $("appList").replaceChildren(...apps.map(([r, i]) => el("div", { class: "app" },
    el("span", { class: "app-name", title: r.value }, appLabels[r.value] || r.value),
    select(info.mobile ? APP_ACTIONS_MOBILE : ACTIONS, r.action, (v) => { r.action = v; }),
    iconButton("remove", "Убрать приложение", () => { draft.userRules.splice(i, 1); setDirty(true); renderApps(); renderRules(); }))));
}

function renderRules() {
  const rules = draft.userRules.map((r, i) => [r, i]).filter(([r]) => r.type !== "process");
  if (!rules.length) {
    $("ruleList").replaceChildren(el("p", { class: "empty" }, "Здесь можно отправить отдельный сайт, сеть или порт через VPN или мимо него."));
    return;
  }
  $("ruleList").replaceChildren(...rules.map(([r, i]) => {
    const type = RULE_TYPES.find((t) => t[0] === r.type) || RULE_TYPES[0];
    const input = el("input", { type: "text", value: r.value, placeholder: type[2], spellcheck: "false" });
    input.addEventListener("input", () => { r.value = input.value; setDirty(true); });
    if (r.type === "geosite" || r.type === "geoip") attachSuggest(input, r.type);
    return el("div", { class: "rule" },
      select(RULE_TYPES.map((t) => [t[0], t[1]]), r.type, (v) => { r.type = v; renderRules(); }),
      input,
      select(ACTIONS, r.action, (v) => { r.action = v; }),
      iconButton("remove", "Удалить правило", () => { draft.userRules.splice(i, 1); setDirty(true); renderRules(); renderApps(); }));
  }));
}

$("addRuleBtn").addEventListener("click", () => {
  draft.userRules.push({ type: "domain", value: "", action: "direct" });
  setDirty(true);
  renderRules();
  const inputs = $("ruleList").querySelectorAll("input");
  if (inputs.length) inputs[inputs.length - 1].focus();
});

// Application picker.
let processes = [];
function addApp(name) {
  name = name.trim();
  if (!name) return;
  if (!draft.userRules.some((r) => r.type === "process" && r.value.toLowerCase() === name.toLowerCase())) {
    draft.userRules.push({ type: "process", value: name, action: "direct" });
    setDirty(true);
  }
  renderApps();
  $("picker").classList.add("hidden");
}
function renderPicker() {
  const q = $("pickerSearch").value.trim().toLowerCase();
  const list = processes.filter((p) => !q || p.name.toLowerCase().includes(q) || (p.label || "").toLowerCase().includes(q)).slice(0, 300);
  $("pickerList").replaceChildren(...(list.length ? list.map((p) => el("button", { class: "pick", onclick: () => addApp(p.name) },
    p.label || p.name, p.label ? el("small", {}, " " + p.name) : null))
    : [el("p", { class: "empty" }, info.mobile ? "Такого приложения нет. Можно добавить по имени пакета." : "Среди запущенных такой программы нет. Можно добавить по имени файла.")]));
}
$("addAppBtn").addEventListener("click", async () => {
  $("pickerSearch").value = "";
  $("picker").classList.remove("hidden");
  $("pickerSearch").focus();
  processes = info.mobile ? await loadAppLabels() : await api("processes").catch(() => []);
  renderPicker();
});
$("pickerSearch").addEventListener("input", renderPicker);
$("pickerSearch").addEventListener("keydown", (e) => { if (e.key === "Enter") addApp($("pickerSearch").value); });
$("pickerManual").addEventListener("click", () => addApp($("pickerSearch").value));
$("pickerClose").addEventListener("click", () => $("picker").classList.add("hidden"));
$("picker").addEventListener("click", (e) => { if (e.target.id === "picker") $("picker").classList.add("hidden"); });

function renderGeo() {
  const sel = $("geoSource");
  sel.replaceChildren(...info.geoSources.map((g) => el("option", { value: g.id }, g.name)), el("option", { value: "custom" }, "Свои ссылки"));
  sel.value = draft.geoSource || "custom";
  const showCustom = () => {
    const g = info.geoSources.find((x) => x.id === sel.value);
    $("geoNote").textContent = g ? g.note : "Любые файлы в формате Xray";
    $("geoCustom").classList.toggle("hidden", !!g);
  };
  sel.onchange = () => { draft.geoSource = sel.value; setDirty(true); showCustom(); };
  showCustom();
  $("geositeUrl").value = draft.geositeUrl;
  $("geoipUrl").value = draft.geoipUrl;
  $("geoInterval").value = String(draft.geoAuto ? (draft.geoIntervalHours || 24) : 0);
  $("geoUpdated").textContent = state.haveGeo ? "Последний раз: " + ago(draft.geoUpdated) : "Ещё не скачаны, это произойдёт при первом подключении";
}

document.querySelectorAll("#view-settings input, #view-settings select, #view-settings textarea").forEach((i) => {
  if (i.id !== "disguise") i.addEventListener("input", () => setDirty(true)); // the icon changes at once
});
$("revertBtn").addEventListener("click", fillSettings);

async function saveSettings() {
  const s = draft;
  const json = $("customRules").value.trim();
  try { s.customRules = json ? JSON.parse(json) : []; }
  catch (err) { throw new Error("В правилах в формате Xray ошибка в JSON: " + err.message); }
  s.userRules = s.userRules.filter((r) => r.value.trim() !== "");
  s.systemProxy = $("sysProxy").checked;
  s.fingerprint = $("fingerprint").value;
  s.antiFreeze = $("antiFreeze").value;
  s.single = $("connMode").value === "single";
  s.antiFreezeRate = Number($("antiFreezeRate").value);
  s.socksPort = Number($("socksPort").value);
  s.httpPort = Number($("httpPort").value);
  s.geoSource = $("geoSource").value;
  s.geositeUrl = $("geositeUrl").value.trim();
  s.geoipUrl = $("geoipUrl").value.trim();
  const hours = Number($("geoInterval").value);
  s.geoAuto = hours > 0;
  if (hours > 0) s.geoIntervalHours = hours;
  s.autostart = $("autostart").checked;
  s.autoConnect = $("autoConnect").checked;
  s.logLevel = $("logLevel").value;
  // Picked on the home screen; what is not sent stays as it is.
  delete s.mode;
  delete s.routing;
  delete s.defaultAction;
  if (info.mobile) {
    s.hideRuApps = $("hideRuApps").checked;
    s.appScope = $("appScope").value;
    s.proxyPort = Number($("proxyPort").value);
  }
  const r = await api("settings", s);
  geoCats = null; // the source may have changed
  setDirty(false);
  toast(r.reconnected ? "Сохранено, nevio переподключился" : "Сохранено");
  await refresh();
  fillSettings();
}
$("saveBtn").addEventListener("click", (e) => busy(e.target, saveSettings));

$("geoBtn").addEventListener("click", (e) => busy(e.target, async () => {
  toast("Скачиваю базы, это около 100 МБ");
  await api("geo/update", {});
  geoCats = null; // new files, new category list
  toast("Базы обновлены");
  await refresh();
  if (!settingsDirty) fillSettings();
}));

// --- logs -----------------------------------------------------------------------------------

async function pollLogs(force) {
  if (!force && !$("view-logs").classList.contains("active")) return;
  const r = await api("logs?from=" + logNext).catch(() => null);
  if (!r || !r.lines || !r.lines.length) return;
  logNext = r.next;
  const box = $("logBox");
  const atBottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 20;
  for (const line of r.lines) {
    const m = line.match(/level=(\w+)/);
    box.append(el("div", { class: m ? "lv-" + m[1] : "" }, line.replace(/^time=\S+ /, "")));
  }
  while (box.childNodes.length > 1500) box.firstChild.remove();
  if (atBottom) box.scrollTop = box.scrollHeight;
}

$("copyLogs").addEventListener("click", async () => {
  await copyText($("logBox").innerText).catch(() => {});
  toast("Логи скопированы");
});

// --- loop -------------------------------------------------------------------------------------

let refreshing = null;
function refresh() {
  // One request at a time; whoever asks meanwhile waits for a fresh one.
  if (refreshing) {
    if (!refreshing.next) refreshing.next = refreshing.then(() => refresh());
    return refreshing.next;
  }
  const p = (async () => {
    try {
      state = await api("state");
      Object.assign(state.data.settings, wished);
      offline = false;
    } catch (e) {
      offline = e.code === "offline";
    }
    if (!state) return;
    renderHome();
    renderServers();
  })();
  refreshing = p;
  return p.finally(() => { if (refreshing === p) refreshing = null; });
}

async function main() {
  info = await api("info");
  if (info.mobile) setupMobile();
  await refresh();
  // The window may open while connected: no sunrise in that case.
  requestAnimationFrame(() => requestAnimationFrame(() => document.documentElement.classList.remove("loading")));
  setInterval(() => { if (!document.hidden && !refreshing) refresh(); }, 1000);
  setInterval(() => { if (!document.hidden) pollLogs(); }, 1000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) refresh(); });
}
main().catch((e) => toast(e.message, true));
