// quod prover, chat layout. Plain browser JS, no build step.
// Text from the server, the model or the user is inserted with textContent,
// except Markdown (your messages, back-translations, explanations), which is
// rendered by marked and sanitized by DOMPurify before it becomes HTML; math
// in it is typeset by KaTeX.
"use strict";

// This page only offers GPT and DeepSeek models, also when the server's
// default would rotate through others.
const ALLOWED_MODEL = /gpt|deepseek/i;
const allowed = (m) => ALLOWED_MODEL.test(m);

// ------------------------------------------------------------------ settings

// The server and the Turnstile site key come from config.js. The page holds
// no access key: after a Cloudflare Turnstile check the server issues a
// session token (an hour) with a server-side limited key's rights, so the
// model filter above is only a convenience.
const CONFIG = window.QUOD_CONFIG || {};

const DEFAULTS = {
  confirm: false, split: true, explain: true,
  attempts: 0, parallel: 0, parallelStatements: 0, budget: 0,
  plan: "", planAttempts: 0, feedback: false,
  chatProver: "", chatAux: "", // "" = the server default, limited to allowed models
};
const SETTINGS_KEY = "quod.prover.settings";
const HISTORY_KEY = "quod.prover.history"; // this browser's jobs, newest first
const OLD_JOBS_KEY = "quod.prover.jobs";    // earlier: job ids only

function loadSettings() {
  const s = { ...DEFAULTS };
  try { Object.assign(s, JSON.parse(localStorage.getItem(SETTINGS_KEY) || "{}")); } catch {}
  return s;
}
function saveSettings(s) {
  try { localStorage.setItem(SETTINGS_KEY, JSON.stringify(s)); } catch {}
}
// A visitor's history lives in this browser: the server forgets their jobs
// after a day (and on restart). A signed-in user's jobs are stored on the
// server; their entries (with .account) are only held in memory here and
// never written to localStorage, so signing out leaves none behind. A
// visitor's entry keeps the input, the last
// known state and, once finished, a compact copy of the result.
const HISTORY_MAX = 100, HISTORY_BYTES = 2_000_000;

function loadHistory() {
  let h = [];
  try { h = JSON.parse(localStorage.getItem(HISTORY_KEY) || "[]"); } catch {}
  if (!Array.isArray(h)) h = [];
  try { // carry over ids stored by an earlier version of this page
    const old = JSON.parse(localStorage.getItem(OLD_JOBS_KEY) || "[]");
    if (Array.isArray(old) && old.length) {
      for (const id of old) if (!h.some((e) => e.id === id)) h.push({ id, input: "", state: "unknown" });
      localStorage.removeItem(OLD_JOBS_KEY);
    }
  } catch {}
  return h;
}
let history = loadHistory();

function saveHistory() {
  const local = history.filter((e) => !e.account).slice(0, HISTORY_MAX);
  for (;;) {
    const json = JSON.stringify(local);
    if (json.length <= HISTORY_BYTES || local.length <= 1) {
      let saved = false;
      try { localStorage.setItem(HISTORY_KEY, json); saved = true; } catch {}
      if (saved || local.length <= 1) break; // storage full or blocked: keep it in memory only
    }
    local.pop(); // drop the oldest until it fits
  }
  history = history.filter((e) => e.account || local.includes(e));
}

// remember updates the job's history entry (creating it first).
function remember(id, fields) {
  let e = history.find((x) => x.id === id);
  if (!e) { e = { id, created: new Date().toISOString(), account: login?.user?.id }; history.unshift(e); }
  Object.assign(e, fields);
  if (e.account) delete e.job; // the server has it
  saveHistory();
  renderHistory();
}

// compactJob keeps what the thread shows, without per-attempt records.
function compactJob(job, splitText) {
  const statements = (job.statements || []).map((s) => ({
    index: s.index, name: s.name, text: s.text, signature: s.signature, back_translation: s.back_translation,
    formalization_notes: s.formalization_notes, answer: s.answer, negation: s.negation, status: s.status,
    back_summary: s.back_summary, checks: s.checks, walkthrough: s.walkthrough, proof: s.proof, lemmas: s.lemmas, explanation: s.explanation,
    research: s.research?.web?.used ? { web: { used: true, found: s.research.web.found, sources: s.research.web.sources } } : undefined,
    error: s.error, verification: s.verification && { ok: s.verification.ok, axioms: s.verification.axioms },
    attempts: { length: (s.attempts || []).length },
  }));
  return { id: job.id, state: job.state, error: job.error, input: job.input, title: job.title, created: job.created,
    started: job.started, finished: job.finished, lean_file: job.lean_file, question: job.question, statements, splitText };
}

let settings = loadSettings();
const PROOF_LINK = /^#proof\/([a-z0-9]+)\/([a-z0-9]+)$/;
let memory = { on: false, lemmas: [] }; // GET /v1/memory
let models = null; // GET /v1/models, or null if unavailable

// ------------------------------------------------------------------ DOM helpers

const $ = (sel) => document.querySelector(sel);

function el(tag, attrs = {}, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) {
    if (c == null || c === false) continue;
    e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return e;
}

const oneLine = (s) => String(s ?? "").replace(/\s+/g, " ").trim();
const money = (x) => "$" + (Math.round((x || 0) * 10000) / 10000);
const secs = (ns) => Math.round((ns || 0) / 1e8) / 10;
const ms = (ns) => Math.round((ns || 0) / 1e6);

function duration(fromIso, toIso) {
  const s = Math.max(0, Math.round((Date.parse(toIso) - Date.parse(fromIso)) / 1000));
  if (!Number.isFinite(s)) return "";
  return s >= 60 ? `${Math.floor(s / 60)}m${String(s % 60).padStart(2, "0")}s` : `${s}s`;
}

// The rendering libraries load after this script; text shown before they
// arrive is redrawn once they have.
let libsLoaded = false;
const pendingRich = new Map();
window.addEventListener("load", () => {
  libsLoaded = true;
  for (const [node, [src, opts]] of pendingRich) if (node.isConnected) richText(node, src, opts);
  pendingRich.clear();
});

// richText renders Markdown with LaTeX math (\\( \\), \\[ \\], $ $, $$ $$) into node.
// Math is set aside before Markdown runs, so its backslashes, underscores
// and asterisks survive, then KaTeX typesets it. Without the sanitizer the
// text is shown as plain text. typed: a person may have written the text, so
// math without delimiters (n^5 - n) is typeset too, see mathtext.js. line:
// one line, such as a title.
function richText(node, text, opts = {}) {
  const src = String(text ?? "");
  node.classList.add("md");
  if (!window.marked || !window.DOMPurify || !window.renderMathInElement) {
    node.textContent = src; // plain until the libraries arrive (see below)
    if (!libsLoaded) pendingRich.set(node, [src, opts]);
    return node;
  }
  const math = [];
  let stashed = src.replace(/(```[\s\S]*?```|`[^`\n]*`)|(\$\$[\s\S]+?\$\$|\\\[[\s\S]+?\\\]|\\\([\s\S]+?\\\)|\\begin\{(array|matrix|pmatrix|bmatrix|Bmatrix|vmatrix|Vmatrix|cases|aligned|gathered|align\*?|gather\*?|equation\*?)\}[\s\S]*?\\end\{\3\}|\$[^\s$](?:[^$\n]*?[^\s$])?\$)/g,
    (m, code, tex) => (code ? code : `@@MATH${math.push(tex) - 1}@@`));
  if (opts.typed) {
    stashed = stashed.split(/(```[\s\S]*?```|`[^`\n]*`|@@MATH\d+@@)/).map((part, i) => (i % 2 ? part
      : MathText.replace(part, (tex) => `@@MATH${math.push(`\\(${tex}\\)`) - 1}@@`))).join("");
  }
  let html = opts.line ? window.marked.parseInline(stashed) : window.marked.parse(stashed, { gfm: true, breaks: true });
  // No images or embeds: model output must not make the browser fetch anything.
  html = window.DOMPurify.sanitize(html, { USE_PROFILES: { html: true },
    FORBID_TAGS: ["img", "picture", "video", "audio", "source", "iframe", "style", "form", "input", "button", "textarea", "select"] });
  const esc = (t) => t.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  node.innerHTML = html.replace(/@@MATH(\d+)@@/g, (_, i) => esc(katexFriendly(math[Number(i)] ?? "")));
  for (const a of node.querySelectorAll("a")) {
    const href = a.getAttribute("href") || "";
    if (PROOF_LINK.test(href)) { a.className = "proof-link"; continue; } // opens here, see openProof
    if (href.startsWith("#")) { a.replaceWith(...a.childNodes); continue; } // nothing it could lead to
    a.target = "_blank"; a.rel = "noopener noreferrer";
  }
  renderMath(node);
  return node;
}

// katexFriendly rewrites table commands KaTeX lacks, so a table still shows
// (without partial lines or merged cells) instead of turning red:
// \multicolumn{n}{spec}{x} and \multirow{n}{w}{x} become x, and \cline{a-b}
// becomes a full \hline at the start of a row (elsewhere it is dropped).
function katexFriendly(tex) {
  // group returns the end index of the {...} group starting at i (or -1).
  const group = (t, i) => {
    while (t[i] === " ") i++;
    if (t[i] !== "{") return -1;
    for (let depth = 0; i < t.length; i++) {
      if (t[i] === "\\") { i++; continue; }
      if (t[i] === "{") depth++;
      else if (t[i] === "}" && --depth === 0) return i + 1;
    }
    return -1;
  };
  for (const cmd of ["\\multicolumn", "\\multirow"]) {
    for (let at = tex.indexOf(cmd); at >= 0; at = tex.indexOf(cmd, at)) {
      let i = at + cmd.length;
      const a = group(tex, i), b = a > 0 ? group(tex, a) : -1, c = b > 0 ? group(tex, b) : -1;
      if (c < 0) { at += cmd.length; continue; }
      const open = tex.indexOf("{", b);
      tex = tex.slice(0, at) + tex.slice(open + 1, c - 1) + tex.slice(c);
    }
  }
  // @{...} column separators are not supported either
  tex = tex.replace(/\\begin\{array\}\{((?:[^{}]|\{[^{}]*\})*)\}/g, (m, spec) => `\\begin{array}{${spec.replace(/@\{[^{}]*\}/g, "")}}`);
  return tex.replace(/(^|\\\\|\\begin\{array\}\{[^{}]*\})(\s*)((?:\\cline\s*\{[^{}]*\}\s*)+)/g, "$1$2\\hline ")
    .replace(/\\cline\s*\{[^{}]*\}/g, "");
}

const MATH_ENVS = ["array", "matrix", "pmatrix", "bmatrix", "Bmatrix", "vmatrix", "Vmatrix", "cases", "aligned", "gathered",
  "align", "align*", "gather", "gather*", "equation", "equation*"];

function renderMath(node) {
  if (!window.renderMathInElement) return;
  try {
    window.renderMathInElement(node, {
      delimiters: [
        { left: "$$", right: "$$", display: true }, { left: "\\[", right: "\\]", display: true },
        { left: "\\(", right: "\\)", display: false }, { left: "$", right: "$", display: false },
        // environments written without $$ around them
        ...MATH_ENVS.map((e) => ({ left: `\\begin{${e}}`, right: `\\end{${e}}`, display: true })),
      ],
      throwOnError: false,
    });
  } catch {}
}

const thread = $("#thread");
function nearBottom() { return thread.scrollTop + thread.clientHeight >= thread.scrollHeight - 40; }
function keepBottom(wasNear) { if (wasNear) thread.scrollTop = thread.scrollHeight; }

// ------------------------------------------------------------------ API

class ApiError extends Error {
  constructor(status, code, message) { super(message); this.status = status; this.code = code; }
}

const base = () => (CONFIG.server || "").replace(/\/+$/, "");
const configured = () => !!(base() && CONFIG.turnstileSiteKey);

// ------------------------------------------------------------------ session

const SESSION_KEY = "quod.prover.session";
const OWNER_KEY = "quod.prover.owner"; // owner ticket: later sessions see the same jobs
let session = null; // { token, expires_at }
// Kept in localStorage so other tabs and reloads reuse it until it expires
// instead of passing the bot check again.
try { session = JSON.parse(localStorage.getItem(SESSION_KEY) || "null"); } catch {}
let sessionPending = null;

function dropSession() {
  session = null;
  try { localStorage.removeItem(SESSION_KEY); } catch {}
}

// token returns the sign-in token if signed in, else a session token,
// passing the bot check for a new one when needed (one at a time, shared by
// concurrent callers).
async function token() {
  if (login?.token && Date.parse(login.expires_at) - Date.now() > 60_000) return login.token;
  if (session?.token && Date.parse(session.expires_at) - Date.now() > 60_000) return session.token;
  sessionPending ??= newSession().finally(() => { sessionPending = null; });
  return sessionPending;
}

async function newSession() {
  const proof = await solveChallenge();
  let res;
  try {
    res = await fetch(base() + "/v1/session", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ turnstile_token: proof, owner_ticket: localStorage.getItem(OWNER_KEY) || "" }),
    });
  } catch {
    throw new ApiError(0, "network", `Cannot reach ${base()}.`);
  }
  let json = null;
  try { json = await res.json(); } catch {}
  if (!res.ok) throw new ApiError(res.status, json?.error?.code || "session", json?.error?.message || `HTTP ${res.status}`);
  session = { token: json.token, expires_at: json.expires_at };
  try {
    localStorage.setItem(SESSION_KEY, JSON.stringify(session));
    if (json.owner_ticket) localStorage.setItem(OWNER_KEY, json.owner_ticket);
  } catch {}
  return json.token;
}

// ------------------------------------------------------------------ sign-in
//
// Signing in (GitHub or Google) is optional. The server sends the browser
// back here with a one-time code in the URL fragment; the page trades it,
// together with the verifier it kept in sessionStorage, for a login token
// (see auth.OAuth on the server). The token is kept in localStorage and
// sent instead of a session token.

const LOGIN_KEY = "quod.prover.login";
const VERIFIER_KEY = "quod.prover.verifier";
let login = null; // { token, expires_at, user: { id, name, provider } }
try { login = JSON.parse(localStorage.getItem(LOGIN_KEY) || "null"); } catch {}
if (login && !(Date.parse(login.expires_at) > Date.now())) login = null;
let providers = [];

function setLogin(v) {
  if (login && login.user?.id !== v?.user?.id) { // signed out: the account's jobs leave this page
    history = history.filter((e) => !e.account);
    accountJobs.asked++; accountJobs.state = ""; accountJobs.user = undefined;
    clearThread();
    renderHistory();
  }
  login = v;
  try { v ? localStorage.setItem(LOGIN_KEY, JSON.stringify(v)) : localStorage.removeItem(LOGIN_KEY); } catch {}
  renderAccount();
}

const b64url = (bytes) => btoa(String.fromCharCode(...new Uint8Array(bytes))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");

async function startSignIn(provider) {
  const verifier = b64url(crypto.getRandomValues(new Uint8Array(32)));
  const challenge = b64url(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier)));
  try { sessionStorage.setItem(VERIFIER_KEY, verifier); } catch {}
  const here = location.href.split("#")[0];
  location.assign(`${base()}/v1/auth/${encodeURIComponent(provider)}/start?` + new URLSearchParams({ return_to: here, challenge }));
}

// finishSignIn handles "#login_code=..." or "#login_error=..." after the
// provider sent the browser back.
async function finishSignIn() {
  const frag = new URLSearchParams(location.hash.slice(1));
  const code = frag.get("login_code"), error = frag.get("login_error");
  if (!code && !error) return;
  clearFragment();
  let verifier = null;
  try { verifier = sessionStorage.getItem(VERIFIER_KEY); sessionStorage.removeItem(VERIFIER_KEY); } catch {}
  if (error) {
    accountNote(error === "access_denied" ? "Sign-in canceled." : error === "disabled" ? "This account is disabled." : "Sign-in failed. Try again.");
    return;
  }
  if (!verifier) { accountNote("Sign-in failed (start it again from this tab)."); return; }
  try {
    const res = await fetch(base() + "/v1/auth/exchange", {
      method: "POST", headers: { "Content-Type": "application/json" }, // The ticket hands the jobs started before signing in to the account.
      body: JSON.stringify({ code, verifier, owner_ticket: localStorage.getItem(OWNER_KEY) || "" }),
    });
    const json = await res.json().catch(() => null);
    if (!res.ok) throw new Error(json?.error?.message || `HTTP ${res.status}`);
    setLogin(json);
  } catch (e) {
    accountNote("Sign-in failed: " + e.message);
  }
}

function clearFragment() {
  try { window.history.replaceState(null, "", location.href.split("#")[0]); } catch { location.hash = ""; }
}

async function signOut() {
  const tok = login?.token;
  setLogin(null);
  if (tok) {
    try { await fetch(base() + "/v1/auth/logout", { method: "POST", headers: { Authorization: "Bearer " + tok } }); } catch {}
  }
  refreshStatus(); refreshJobs(); refreshModels();
}

function accountNote(text) {
  const n = $("#account-note");
  n.textContent = text;
  n.hidden = !text;
  if (text) setTimeout(() => { if (n.textContent === text) n.hidden = true; }, 8000);
}

async function loadProviders() {
  if (!base()) return;
  try {
    const res = await fetch(base() + "/v1/auth/providers");
    if (res.ok) providers = (await res.json()).providers || [];
  } catch {}
  renderAccount();
}

function renderAccount() {
  const box = $("#account");
  box.hidden = !login && !providers.length;
  $("#signed-in").hidden = !login;
  $("#signed-out").hidden = !!login;
  renderMemoryTab();
  $("#jobs-where").textContent = login ? "Chats are saved to your account."
    : providers.length ? "History is kept in this browser only. Sign in to save it." : "History is kept in this browser only.";
  if (login) {
    $("#account-name").textContent = login.user?.name || login.user?.id || "signed in";
    $("#account-name").title = (login.user?.provider ? `Signed in with ${login.user.provider}` : "Signed in");
  } else {
    $("#provider-list").replaceChildren(...providers.map((p) =>
      el("button", { type: "button", class: "ghost provider", onclick: () => startSignIn(p.name) }, `Continue with ${p.label}`)));
  }
}

// solveChallenge runs Cloudflare Turnstile in #challenge. It stays invisible
// unless Cloudflare wants the visitor to click; #conn shows the page is
// still connecting meanwhile.
let widget = null;
let waiters = [];
function solveChallenge() {
  return new Promise((resolve, reject) => {
    waiters.push({ resolve, reject });
    const settle = (fn) => { const w = waiters; waiters = []; for (const x of w) fn(x); };
    const start = (tries = 0) => {
      const ts = window.turnstile;
      if (!ts) {
        if (tries > 150) return settle((x) => x.reject(new ApiError(0, "challenge", "The bot check did not load (is challenges.cloudflare.com blocked?).")));
        return setTimeout(() => start(tries + 1), 100);
      }
      $("#challenge").hidden = false;
      if (widget == null) {
        widget = ts.render("#challenge", {
          sitekey: CONFIG.turnstileSiteKey, appearance: "interaction-only", action: "session",
          callback: (t) => { $("#challenge").hidden = true; settle((x) => x.resolve(t)); },
          "error-callback": () => { settle((x) => x.reject(new ApiError(0, "challenge", "The bot check failed. Reload the page to try again."))); return true; },
        });
      } else {
        ts.reset(widget);
      }
    };
    if (waiters.length === 1) start();
  });
}

// dropCredentials forgets whichever token was refused: a sign-in that ended
// (expired, signed out elsewhere, disabled) falls back to a visitor session.
function dropCredentials() {
  if (login) { setLogin(null); accountNote("You were signed out."); } else dropSession();
}

async function authHeaders(extra = {}) {
  return { ...extra, Authorization: "Bearer " + (await token()) };
}

// api calls the server. A GET that fails to connect is tried twice more; other
// methods are not, as the server may have acted on the lost request.
async function api(method, path, body, retried = false, tries = 0) {
  if (!configured()) throw new ApiError(0, "not_configured", "This page has no server configured.");
  let res;
  try {
    res = await fetch(base() + path, {
      method,
      headers: await authHeaders(body ? { "Content-Type": "application/json" } : {}),
      body: body ? JSON.stringify(body) : undefined,
    });
  } catch (e) {
    if (e instanceof ApiError) throw e;
    if (method === "GET" && tries < 2) {
      await new Promise((r) => setTimeout(r, 1000 * (tries + 1)));
      return api(method, path, body, retried, tries + 1);
    }
    throw new ApiError(0, "network", `Cannot reach ${base()} (network error or CORS not allowed for this page).`);
  }
  if (res.status === 401 && !retried) { dropCredentials(); return api(method, path, body, true, tries); }
  const text = await res.text();
  let json = null;
  try { json = JSON.parse(text); } catch {}
  if (!res.ok) {
    const err = json?.error || {};
    let msg = err.message || text || res.statusText;
    const retry = res.headers.get("Retry-After");
    if (retry) msg += ` (retry in ${retry}s)`;
    throw new ApiError(res.status, err.code || "http_" + res.status, `HTTP ${res.status}: ${msg}`);
  }
  return json;
}

// streamEvents follows an SSE stream (path) with fetch (EventSource cannot
// send the Authorization header), resuming with Last-Event-ID on drops.
// A finished job replays its whole history and ends.
async function streamEvents(path, onEvent, signal, onDrop) {
  let last = 0, tries = 0;
  for (;;) {
    let ended = false;
    try {
      const res = await fetch(base() + path, {
        headers: await authHeaders({ "Accept": "text/event-stream", "Last-Event-ID": String(last) }),
        signal,
      });
      if (res.status === 401) { dropCredentials(); throw new ApiError(0, "session", "session expired"); }
      if (!res.ok) {
        const t = await res.text();
        let m = t; try { m = JSON.parse(t).error.message; } catch {}
        throw new ApiError(res.status, "stream", `HTTP ${res.status}: ${m}`);
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        let i;
        while ((i = buf.indexOf("\n\n")) >= 0) {
          const block = buf.slice(0, i);
          buf = buf.slice(i + 2);
          let id = null, type = "message", data = "";
          for (const line of block.split("\n")) {
            if (line.startsWith("id:")) id = line.slice(3).trim();
            else if (line.startsWith("event:")) type = line.slice(6).trim();
            else if (line.startsWith("data:")) data += line.slice(5).trim();
          }
          if (type === "end") { ended = true; break; }
          if (!data) continue;
          if (id) last = Number(id) || last;
          let ev; try { ev = JSON.parse(data); } catch { continue; }
          tries = 0;
          await onEvent(ev);
        }
        if (ended) break;
      }
    } catch (e) {
      if (signal?.aborted) return;
      if (e instanceof ApiError && e.status && e.status !== 429 && e.status < 500) throw e;
      if (++tries > 10) throw new ApiError(0, "stream", "Lost the connection (the work continues on the server; reopen this chat to see it).");
    }
    if (ended || signal?.aborted) return;
    onDrop?.(last);
    await new Promise((r) => setTimeout(r, 2000));
  }
}

// ------------------------------------------------------------------ event text

function describe(ev) {
  const tag = ev.stmt > 0 ? `stmt_${ev.stmt}: ` : "";
  const a = ev.attempt;
  switch (ev.type) {
    case "state": return ["dim", `state → ${ev.state}`];
    case "question": return ["dim", "a question: answered in the chat"];
    case "split": return ["dim", `split into ${ev.message}`];
    case "formalizing": return ["dim", `${tag}formalizing (${ev.message})`];
    case "statement_error": return ["bad", `${tag}Lean rejected the statement: ${(ev.message || "").split("\n")[0]}`];
    case "formalized": {
      const s = ev.statement || {};
      return ["", `${tag}formalized: theorem ${s.name} ${oneLine(s.signature)}`];
    }
    case "revising": return ["warn", `${tag}re-formalizing: ${ev.message}`];
    case "confirm_required": return ["warn", `${tag}waiting for your confirmation`];
    case "attempt": {
      if (a.stage === "auto") return ["ok", `${tag}automation \`${a.body}\` ✓ verified`];
      const status = a.verified ? (a.stage === "outline" ? "✓ accepted" : "✓ verified")
        : "✗ " + (a.error_kinds || []).join(", ") + (a.free ? " (free)" : "");
      const tools = a.tool_calls ? `, ${a.tool_calls} tool calls` : "";
      return [a.verified ? "ok" : "", `${tag}[${a.stage}${a.model ? " " + a.model : ""}] attempt ${a.session}.${a.n} ${status}  (llm ${secs(a.llm_time)}s${tools}, lean ${ms(a.lean_time)}ms, ${money(a.cost_usd)})`];
    }
    case "stage": case "automation": case "thinking": case "research": case "repair": return ["dim", tag + ev.message];
    case "restarted": case "gave_up": case "timed_out": return ["warn", tag + ev.message];
    case "planning": case "planned": case "step_done": return ["", tag + ev.message];
    case "proved": return ["ok", `${tag}PROVED`];
    case "disproved": return ["warn", `${tag}DISPROVED: the statement is false (Lean proved its negation)`];
    case "rejected": return ["bad", `${tag}REJECTED: ${ev.message || ""}`];
    case "failed": return ["bad", `${tag}FAILED: ${ev.statement?.error || ""}`];
    case "explained": return ["dim", `${tag}explanation ready`];
    case "verifying": return ["dim", `${ev.message}…`];
    case "verified": return ["ok", `verified: ${ev.message}`];
    case "error": return ["bad", `${tag}error: ${ev.message}`];
    case "done": return ["ok", `done: ${ev.message}`];
    case "note": return ["dim", ev.message];
    default: return ["", `${ev.type} ${ev.message || ""}`];
  }
}

// activity is the short line under a statement's header while it runs.
function activity(ev) {
  const a = ev.attempt;
  switch (ev.type) {
    case "formalizing": return "formalizing";
    case "statement_error": return "Lean rejected the statement; formalizing again";
    case "revising": return "re-formalizing";
    case "stage": return (ev.message || "").replace(/:.*?effort \S+,\s*/, ": ");
    case "automation": return ev.message;
    case "attempt":
      if (a.stage === "auto") return `closed by automation: ${a.body}`;
      return `attempt ${a.session}.${a.n} ${a.verified ? "✓" : "✗ " + (a.error_kinds || []).join(", ")}${a.model ? " · " + a.model : ""}`;
    case "planning": case "planned": case "step_done": case "restarted": case "gave_up": case "timed_out":
      return ev.message;
    default: return null;
  }
}

// ------------------------------------------------------------------ exchanges

const BADGE = {
  pending: ["", "waiting"], formalizing: ["run", "formalizing"], proving: ["run", "proving"],
  confirm: ["warn", "check the statement"], proved: ["ok", "proved"], failed: ["bad", "failed"],
  disproved: ["dis", "disproved"],
  rejected: ["bad", "rejected"], canceled: ["bad", "canceled"], unverified: ["warn", "unverified"],
};

let exchanges = []; // exchanges shown in the thread
// Proposals already answered here ("job:stmt:signature"): a replayed
// history or a reopened job never asks about them again.
const answered = new Set();
const proposalKey = (jobId, p) => `${jobId}:${p.index}:${p.signature}`;
let shownJob = null; // job opened from the list (thread shows only it)

const emptyState = $("#empty");

function clearThread() {
  for (const x of exchanges) x.abort.abort();
  exchanges = [];
  chat.abort?.abort();
  chat = newChat();
  thread.replaceChildren(emptyState);
  emptyState.hidden = false;
  shownJob = null;
  renderHistory();
  renderComposer();
}

// newExchange shows a job: the user's message and the reply. child is a job
// started from the chat: it has no message of its own, and the sidebar and
// the history know it only as part of the chat.
function newExchange(input, images = [], child = false) {
  emptyState.hidden = true;
  const x = {
    id: null, child, abort: new AbortController(), stmts: new Map(), t0: null, finished: false,
    status: el("p", { class: "reply-status" }, "Submitting…"),
    list: el("div", { class: "reply-body" }),
    summary: el("span", { class: "summary" }),
    events: el("ol", { class: "events", hidden: true }),
  };
  x.logBtn = el("button", { type: "button", class: "ghost small", "aria-expanded": "false", onclick: () => {
    x.events.hidden = !x.events.hidden;
    x.logBtn.setAttribute("aria-expanded", String(!x.events.hidden));
    x.logBtn.textContent = x.events.hidden ? `Show events (${x.events.children.length})` : "Hide events";
  } }, "Show events");
  x.cancelBtn = el("button", { type: "button", class: "ghost small danger", hidden: true, onclick: () => cancelJob(x) }, "Cancel");
  x.dlBtn = el("button", { type: "button", class: "small", hidden: true }, "Download .lean");
  x.cards = el("div", { class: "reply-body" });
  const foot = el("div", { class: "reply-foot" }, x.summary, el("span", { class: "spacer" }), x.cancelBtn, x.logBtn, x.dlBtn);
  const reply = x.reply = el("div", { class: "reply" },
    el("div", { class: "avatar", "aria-hidden": "true" }, "q"),
    el("div", { class: "reply-body" }, x.status, x.cards, foot, x.events));
  const user = child ? [] : userMessage(input, images);
  x.root = el("section", { class: "exchange", "aria-label": "Job" }, ...user, reply);
  thread.append(x.root);
  thread.scrollTop = thread.scrollHeight;
  exchanges.push(x);
  return x;
}

function userMessage(text, images = []) {
  const parts = [];
  if (images.length) parts.push(el("div", { class: "user-images" }, images.map((u) => el("img", { src: u, alt: "Image sent with the message" }))));
  parts.push(richText(el("div", { class: "user-msg" }), text, { typed: true }));
  return parts;
}

function logEvent(x, ev) {
  const t = ev.time ? Date.parse(ev.time) : Date.now();
  if (x.t0 == null) x.t0 = t;
  const [cls, text] = describe(ev);
  const li = el("li", {}, el("span", { class: "t" }, Math.round((t - x.t0) / 1000) + "s"), el("span", { class: "msg " + cls }, text));
  if (settings.feedback && ev.type === "attempt" && !ev.attempt.verified && ev.attempt.feedback) {
    li.lastChild.append(el("pre", { class: "wrap" }, ev.attempt.feedback));
  }
  x.events.append(li);
  if (x.events.hidden) x.logBtn.textContent = `Show events (${x.events.children.length})`;
}

function card(x, idx) {
  let c = x.stmts.get(idx);
  if (c) return c;
  c = {
    badge: el("span", { class: "badge" }),
    activity: el("span", { class: "activity" }),
    text: el("div", { class: "text", hidden: true }),
    sig: el("pre", { class: "wrap", hidden: true }),
    means: el("div", { class: "means math", hidden: true }),
    summary: el("div", { class: "summary-line", hidden: true }),
    assume: el("div", { class: "assume", hidden: true }),
    negation: el("div", { class: "negation", hidden: true }),
    answer: el("div", { class: "answer", hidden: true }),
    extra: el("div", { class: "reply-body" }),
  };
  c.root = el("article", { class: "card stmt" },
    el("div", { class: "stmt-head" }, el("strong", {}, `stmt_${idx}`), c.badge, c.activity),
    c.text, c.answer, c.negation, c.summary, c.assume, c.sig, c.means, c.extra);
  // keep cards in statement order
  const after = [...x.stmts.keys()].filter((k) => k > idx).sort((a, b) => a - b)[0];
  if (after != null) x.cards.insertBefore(c.root, x.stmts.get(after).root); else x.cards.append(c.root);
  x.stmts.set(idx, c);
  setBadge(c, "pending");
  return c;
}

function setBadge(c, status) {
  const [cls, label] = BADGE[status] || ["", status];
  c.badge.className = "badge " + cls;
  c.badge.textContent = label;
  c.root.classList.toggle("waiting", status === "confirm");
}

function fillStatement(c, s) {
  if (s.negation) {
    // False: Lean proved the negation, shown above the original statement.
    c.negation.replaceChildren(
      el("p", { class: "negation-head" }, el("strong", {}, "False."), " Lean proved its negation:"),
      el("pre", { class: "wrap" }, `theorem ${s.name}_false ${s.negation.trim()}`));
    c.negation.hidden = false;
  }
  if (s.text) { richText(c.text, s.text, { typed: true }); c.text.hidden = false; }
  if (s.signature) { c.sig.textContent = `theorem ${s.name} ${s.signature.trim()}`; c.sig.hidden = false; }
  // "In short" first; the exact reading of the Lean statement on demand.
  if (s.back_summary) {
    richText(c.summary, "**In short, Lean states:** " + s.back_summary);
    c.summary.hidden = false;
  }
  if (s.back_translation) {
    const body = richText(el("div", {}), (s.back_summary ? "" : "**Means:** ") + s.back_translation);
    if (s.back_summary) {
      body.hidden = true;
      const btn = el("button", { type: "button", class: "link-button", "aria-expanded": "false", onclick: () => {
        body.hidden = !body.hidden;
        btn.textContent = body.hidden ? "Show the exact reading" : "Hide the exact reading";
        btn.setAttribute("aria-expanded", String(!body.hidden));
      } }, "Show the exact reading");
      c.means.replaceChildren(btn, body);
    } else {
      c.means.replaceChildren(body);
    }
    c.means.hidden = false;
  }
  // The formalizer's interpretation choices and the faithfulness check's
  // points: where a formalization can go wrong, so they are shown up front.
  const notes = String(s.formalization_notes ?? "").split("\n").map((l) => l.replace(/^\s*[-*•]\s*/, "").trim())
    .filter((l) => l && !/^(none|không có|aucun|keine)\.?$/i.test(l));
  const checks = s.checks || [];
  if (notes.length || checks.length) {
    const list = el("ul", {});
    for (const ch of checks) {
      const warn = ch.startsWith("⚠");
      list.append(richText(el("li", { class: warn ? "assume-check warn" : "assume-check" }), warn ? ch : "Check: " + ch));
    }
    for (const n of notes) list.append(richText(el("li", {}), n));
    c.assume.replaceChildren(el("div", { class: "assume-head" }, "Assumptions"), list);
    c.assume.hidden = false;
  }
  if (s.answer) {
    // The theorem states the answer, so it is checked exactly when the proof is.
    const state = s.status === "proved" ? ["ok", "✓ proved"] : s.status === "disproved" ? ["bad", "✗ wrong (disproved)"]
      : ["failed", "rejected", "canceled", "unverified"].includes(s.status) ? ["bad", "not proved"] : ["", "to be proved"];
    c.answer.replaceChildren(el("span", { class: "answer-label" }, "Answer"), richText(el("span", { class: "answer-value" }), s.answer),
      el("span", { class: "answer-state " + state[0] }, state[1]));
    c.answer.hidden = false;
  }
}

async function onEvent(x, ev) {
  logEvent(x, ev);
  const wasNear = nearBottom();
  const c = ev.stmt > 0 ? card(x, ev.stmt) : null;
  const act = c && activity(ev);
  if (act) c.activity.textContent = act;
  switch (ev.type) {
    case "split": if (x.id && !x.child && ev.title) remember(x.id, { title: ev.title }); x.status.textContent = ev.message.replace(/^(\d+) statement\(s\)/, (m, n) => `${n} statement${n === "1" ? "" : "s"}`) + "."; break;
    case "question": // the chat assistant answers it instead
      if (x.id && !x.child && ev.title) remember(x.id, { title: ev.title });
      x.status.textContent = "Thinking…"; x.cancelBtn.hidden = true;
      break;
    case "state":
      if (x.id && !x.child && ev.state) remember(x.id, { state: ev.state });
      if (["queued", "running"].includes(ev.state) && !x.stmts.size) x.status.textContent = ev.state === "queued" ? "Queued…" : "Working…";
      if (["done", "failed", "canceled"].includes(ev.state)) x.cancelBtn.hidden = true;
      break;
    case "formalizing": setBadge(c, "formalizing"); break;
    case "formalized": fillStatement(c, ev.statement || {}); setBadge(c, "proving"); break;
    case "confirm_required":
      if (ev.proposal) {
        fillStatement(c, { text: ev.proposal.text, name: ev.proposal.name, signature: ev.proposal.signature, back_translation: ev.proposal.back_translation,
          back_summary: ev.proposal.back_summary, checks: ev.proposal.checks, formalization_notes: ev.proposal.notes });
        // Ask only if it is still pending (a finished job replays its history).
        try {
          const job = await api("GET", `/v1/jobs/${encodeURIComponent(x.id)}`);
          if (job.pending_confirmation?.index === ev.proposal.index) showConfirm(x, c, ev.proposal);
        } catch {}
      }
      break;
    case "disproved":
      setBadge(c, "disproved"); c.activity.textContent = "";
      if (ev.statement) fillStatement(c, ev.statement);
      break;
    case "proved": {
      setBadge(c, "proved"); c.activity.textContent = "";
      const st = c.answer.querySelector(".answer-state");
      if (st) { st.className = "answer-state ok"; st.textContent = "✓ proved"; }
      break;
    }
    case "failed": setBadge(c, "failed"); showError(c, ev.statement?.error); break;
    case "rejected": setBadge(c, "rejected"); showError(c, ev.message); break;
    case "error": if (c) showError(c, ev.message); else { x.status.textContent = ev.message; x.status.className = "reply-status bad"; } break;
    case "explained": if (ev.message) showExplanation(c, ev.message); break;
    case "verifying": x.summary.textContent = "Re-checking proofs independently…"; break;
    case "verified": x.summary.textContent = "Proofs re-checked. Finishing up…"; break; // an explanation may still be on its way
  }
  keepBottom(wasNear);
}

function showExplanation(c, text) {
  c.extra.querySelector(".explanation-block")?.remove();
  const exp = richText(el("div", { class: "explanation" }), text);
  const btn = el("button", { type: "button", class: "ghost small", "aria-expanded": "true", onclick: () => {
    exp.hidden = !exp.hidden;
    btn.textContent = exp.hidden ? "Show explanation" : "Hide explanation";
    btn.setAttribute("aria-expanded", String(!exp.hidden));
  } }, "Hide explanation");
  c.extra.append(el("div", { class: "explanation-block" }, el("div", { class: "explanation-head" }, el("strong", {}, "Explanation"), btn), exp));
}

function showError(c, msg) {
  if (!msg) return;
  c.extra.querySelector(".error")?.remove();
  c.extra.prepend(el("p", { class: "error" }, msg));
}

function showConfirm(x, c, p) {
  if (c.extra.querySelector(".confirm-box")) return;
  if (answered.has(proposalKey(x.id, p))) { setBadge(c, "proving"); return; }
  setBadge(c, "confirm");
  c.activity.textContent = "";
  const correction = el("textarea", { rows: 2, placeholder: "Correction, e.g. x is a real number, not a natural number" });
  const box = el("div", { class: "confirm-box" });
  const send = async (decision) => {
    box.querySelectorAll("button").forEach((b) => (b.disabled = true));
    try {
      await api("POST", `/v1/jobs/${encodeURIComponent(x.id)}/confirm`, { stmt: p.index, ...decision });
      answered.add(proposalKey(x.id, p));
      box.remove();
      setBadge(c, decision.accept ? "proving" : decision.correction ? "formalizing" : "canceled");
      refreshJobs();
    } catch (e) {
      if (e.code === "no_pending_confirmation") { // answered already (another tab, or a timeout)
        answered.add(proposalKey(x.id, p));
        box.remove();
        setBadge(c, "proving");
        return;
      }
      box.querySelectorAll("button").forEach((b) => (b.disabled = false));
      showError(c, e.message);
    }
  };
  box.append(
    el("div", { class: "actions" },
      el("button", { type: "button", class: "primary small", onclick: () => send({ accept: true }) }, "Looks right, prove it"),
      el("button", { type: "button", class: "small", onclick: () => {
        if (correction.hidden) { correction.hidden = false; correction.focus(); return; }
        const t = correction.value.trim();
        if (t) send({ accept: false, correction: t }); else correction.focus();
      } }, "Correct it…"),
      el("button", { type: "button", class: "ghost small danger", onclick: () => send({ accept: false }) }, "Skip")),
    correction);
  correction.hidden = true;
  c.extra.append(box);
  refreshJobs();
}

function renderFinal(x, job) {
  x.cancelBtn.hidden = true;
  x.saved = compactJob(job, x.status.textContent);
  x.finished = true;
  if (x.child) { saveChat(); renderThinking(); }
  if (!x.child && job.id && ["done", "failed", "canceled"].includes(job.state)) {
    const ss = job.statements || [];
    remember(job.id, { input: job.input, title: job.title || history.find((e) => e.id === job.id)?.title, state: job.state, proved: ss.filter((s) => s.status === "proved").length,
      disproved: ss.filter((s) => s.status === "disproved").length,
      total: ss.length, question: job.question, job: x.saved });
  }
  if (job.question) { // nothing was proved: show only the answer, which is in the chat
    x.reply.hidden = true;
    if (exchanges.includes(x)) showChat(job);
    return;
  }
  for (const s of job.statements || []) {
    const c = card(x, s.index);
    fillStatement(c, s);
    setBadge(c, s.status);
    c.activity.textContent = s.attempts?.length ? `${s.attempts.length} attempt${s.attempts.length === 1 ? "" : "s"}` : "";
    c.extra.replaceChildren();
    if (s.error && s.status !== "proved") c.extra.append(el("p", { class: "error" }, s.error));
    const actions = el("div", { class: "actions" });
    if (s.proof) {
      const what = s.status === "disproved" ? "disproof" : "proof";
      const pre = el("pre", { hidden: true }, s.proof);
      const btn = el("button", { type: "button", class: "small", "aria-expanded": "false", onclick: () => {
        pre.hidden = !pre.hidden;
        btn.textContent = (pre.hidden ? "Show " : "Hide ") + what;
        btn.setAttribute("aria-expanded", String(!pre.hidden));
      } }, "Show " + what);
      actions.append(btn, copyButton(() => s.proof, "Copy " + what));
      c.extra.append(actions, pre);
    }
    const web = s.research?.web;
    if (web?.used && web.sources?.length) {
      c.extra.append(el("div", { class: "lemmas" },
        el("p", { class: "muted small-note" }, web.found === "similar" ? "The prover had a solution of a similar problem from the web as a hint:" : "The prover had a published solution from the web as a hint:"),
        el("ul", {}, ...web.sources.filter((u) => /^https?:\/\//.test(u)).map((u) => el("li", {},
          el("a", { href: u, target: "_blank", rel: "noopener noreferrer" }, u.replace(/^https?:\/\/(www\.)?/, "")))))));
    }
    if (s.lemmas?.length) {
      c.extra.append(el("div", { class: "lemmas" }, el("p", { class: "muted small-note" }, "Uses what you proved earlier:"),
        el("ul", {}, ...s.lemmas.map((l) => {
          const li = el("li", {}, richText(el("div", {}), l.text));
          if (l.job) li.append(el("a", { class: "proof-link", href: `#proof/${l.chat}/${l.job}` }, "Open that proof"));
          return li;
        }))));
    }
    if (s.explanation) showExplanation(c, s.explanation);
    if (s.walkthrough) {
      const body = richText(el("div", { class: "walkthrough", hidden: true }), s.walkthrough);
      const btn = el("button", { type: "button", class: "link-button", "aria-expanded": "false", onclick: () => {
        body.hidden = !body.hidden;
        btn.textContent = body.hidden ? "Show the Lean walkthrough" : "Hide the Lean walkthrough";
        btn.setAttribute("aria-expanded", String(!body.hidden));
      } }, "Show the Lean walkthrough");
      c.extra.append(el("div", { class: "walkthrough-block" }, btn,
        el("span", { class: "muted small-note" }, " · a description of the proof, not checked by Lean"), body));
    }
    if (s.verification?.ok) {
      c.extra.append(el("p", { class: "verified" }, `✓ Kernel re-check · axioms: ${(s.verification.axioms || []).join(", ")}`));
    }
  }
  const total = (job.statements || []).length;
  const proved = (job.statements || []).filter((s) => s.status === "proved").length;
  const disproved = (job.statements || []).filter((s) => s.status === "disproved").length;
  const took = job.started && job.finished ? " · " + duration(job.started, job.finished) : "";
  if (job.state === "done") {
    const settled = (job.statements || []).filter((s) => s.status === "proved" || s.status === "disproved");
    const checked = settled.length && settled.every((s) => s.verification?.ok);
    x.summary.textContent = `${proved}/${total} proved${disproved ? ` · ${disproved} disproved` : ""}${checked ? " · kernel re-check ✓" : ""}${took}`;
    x.summary.className = "summary " + (proved + disproved === total && total ? "ok" : "bad");
  } else {
    x.summary.textContent = `${job.state}${job.error ? ": " + job.error : ""}${took}`;
    x.summary.className = "summary bad";
  }
  if (job.lean_file) {
    x.dlBtn.hidden = false;
    x.dlBtn.onclick = () => {
      const a = el("a", { href: URL.createObjectURL(new Blob([job.lean_file], { type: "text/plain" })), download: `quod-${job.id}.lean` });
      a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    };
  }
}

function copyButton(getText, label) {
  const b = el("button", { type: "button", class: "ghost small" }, label);
  b.addEventListener("click", async () => {
    try { await navigator.clipboard.writeText(getText()); b.textContent = "Copied"; setTimeout(() => (b.textContent = label), 1200); } catch {}
  });
  return b;
}

async function follow(x) {
  x.cancelBtn.hidden = false;
  try {
    await streamEvents(`/v1/jobs/${encodeURIComponent(x.id)}/events${settings.feedback ? "?detail=full" : ""}`, (ev) => onEvent(x, ev), x.abort.signal,
      (last) => logEvent(x, { type: "note", message: `stream dropped after event ${last}, reconnecting…` }));
  } catch (e) {
    if (!x.abort.signal.aborted) { x.status.textContent = e.message; x.status.className = "reply-status bad"; }
  }
  if (x.abort.signal.aborted) return;
  try {
    const job = await api("GET", `/v1/jobs/${encodeURIComponent(x.id)}${settings.feedback ? "?detail=full" : ""}`);
    const wasNear = nearBottom();
    renderFinal(x, job);
    keepBottom(wasNear); // the assistant may write below it next
  } catch (e) { x.summary.textContent = e.message; x.summary.className = "summary bad"; }
  refreshJobs(); refreshStatus();
}

// ------------------------------------------------------------------ chat
//
// The first message starts a proof job; the following ones go to the chat
// about it (POST /v1/jobs/{id}/messages), where a model answers and may
// start more jobs. The server sends the chat as numbered items, each again
// as a whole when it changes.

let chat = newChat(); // the chat shown in the thread

function newChat() {
  return { items: new Map(), busy: false, sending: false, abort: null,
    loading: null, // id of the chat being loaded into the thread
    following: false, // its changes are being streamed
    sent: 0, // messages sent from this page
    shownAt: 0, // items there when the answer began
    thinking: el("div", { class: "reply thinking" }, el("div", { class: "avatar", "aria-hidden": "true" }, "q"), el("p", { class: "reply-status muted" }, "Thinking…")) };
}

// rootJob is the job the shown chat started with, once it has an id.
const rootJob = () => exchanges.find((x) => x.id && !x.child);

function showItem(it, images) {
  const wasNear = nearBottom();
  let v = chat.items.get(it.n);
  if (v) {
    if (v.it.text !== it.text && v.body) richText(v.body, it.text || "");
    if (v.tool) renderTool(v.tool, it);
    v.it = it;
  } else {
    v = { it };
    chat.items.set(it.n, v);
    if (it.type === "job") {
      const x = newExchange("", [], true);
      x.id = it.job_id;
      v.x = x;
      x.status.textContent = "Starting a proof job…";
      if (it.job) { x.status.textContent = it.job.splitText || ""; x.logBtn.hidden = true; renderFinal(x, it.job); } // from this browser's history
      else follow(x);
    } else if (it.type === "user") {
      thread.append(el("section", { class: "exchange", "aria-label": "Your message" }, ...userMessage(it.text, images)));
    } else if (["search", "lean", "memory", "web"].includes(it.type)) {
      v.tool = el("details", { class: "chat-tool" });
      renderTool(v.tool, it);
      thread.append(el("section", { class: "exchange", "aria-label": it.type === "lean" ? "Lean code run by the assistant" : it.type === "memory" ? "Memory search by the assistant" : it.type === "web" ? "Web search by the assistant" : "Mathlib search by the assistant" }, v.tool));
    } else if (it.type === "figure") {
      const fig = Figure.draw(it.output, it.text, richText);
      thread.append(el("section", { class: "exchange", "aria-label": "Picture by the assistant" }, fig));
      fig.render?.();
      v.done = true;
    } else if (it.type === "note") {
      thread.append(el("section", { class: "exchange" }, el("p", { class: "chat-note" }, it.text)));
    } else {
      v.body = richText(el("div", { class: "chat-text" }), it.text || "");
      thread.append(el("section", { class: "exchange", "aria-label": "Answer" }, el("div", { class: "reply" },
        el("div", { class: "avatar", "aria-hidden": "true" }, "q"),
        el("div", { class: "reply-body" }, v.body))));
    }
  }
  renderThinking();
  keepBottom(wasNear || (!!images && it.type === "user"));
}

// renderTool shows a Mathlib search or Lean code the assistant ran. "Lean
// accepts" is said of the code only: what it states may not be the claim.
function renderTool(box, it) {
  const lean = it.type === "lean", web = it.type === "web", running = it.status === "running";
  const noProof = /^No errors, but/.test(it.output || "");
  const outcome = running ? "running…" : !lean ? "" : it.status !== "ok" ? "errors" : noProof ? "incomplete (sorry)" : "no errors";
  box.replaceChildren(
    el("summary", {}, el("span", {}, lean ? "Ran Lean code" : web ? "Searched the web: " : it.type !== "memory" ? "Searched Mathlib: " : it.text ? "Searched your memory: " : "Looked through your memory"), lean || !it.text ? "" : web ? el("span", {}, it.text.length > 160 ? it.text.slice(0, 160) + "…" : it.text) : el("code", {}, it.text),
      outcome && el("span", { class: "outcome " + (running || noProof ? "" : it.status === "ok" ? "ok" : "bad") }, " · " + outcome)),
    lean ? el("pre", { class: "code" }, it.text) : "",
    !it.output ? "" : web ? richText(el("div", { class: "output" }), it.output) : el("pre", { class: "output" }, it.output));
}

// renderThinking shows "Thinking…" at the end while the model has neither
// begun to write nor a search or Lean run going.
function renderThinking() {
  const last = [...chat.items.values()].pop();
  const waiting = chat.busy && (!last || chat.items.size <= chat.shownAt || last.it.type === "user" || last.it.type === "job"
    || last.done || (last.tool && last.it.status !== "running"));
  if (waiting) thread.append(chat.thinking); else chat.thinking.remove();
}

function renderComposer() {
  const root = rootJob();
  $("#submit").textContent = "Send";
  $("#chat-hint").hidden = !root;
  $("#submit").hidden = chat.busy;
  $("#submit").disabled = readsInFlight > 0 || chat.sending || !!chat.loading;
  $("#stop").hidden = !chat.busy;
  $("#input").placeholder = root ? "Ask about the proof, or for a variant to prove… (Ctrl/⌘ Enter to send)"
    : "State what to prove, ask a question, or attach / paste a picture… (Ctrl/⌘ Enter to send)";
}

// setAnswering notes that an answer began or ended. Proofs may still run
// then: the assistant writes again when they have finished.
function setAnswering(c, on) {
  if (c.busy === on) return;
  c.busy = on;
  if (on) c.shownAt = c.items.size;
  if (c !== chat) return;
  const wasNear = nearBottom();
  renderComposer(); renderThinking();
  keepBottom(wasNear);
  if (!on) { saveChat(); refreshStatus(); }
}

// followChat shows the chat's changes until no answer is being written and
// no proof is to be reported on.
async function followChat(rootId) {
  const c = chat;
  if (c.following) return;
  c.following = true;
  c.abort = new AbortController();
  try {
    let sent;
    do { // again if a message was sent just as the stream ended
      sent = c.sent;
      await streamEvents(`/v1/jobs/${encodeURIComponent(rootId)}/chat/events?state=1`, (ev) => {
        if ("answering" in ev) setAnswering(c, ev.answering); else if (c === chat) showItem(ev);
      }, c.abort.signal);
    } while (sent !== c.sent && !c.abort.signal.aborted);
  } catch (e) {
    if (c === chat && !c.abort.signal.aborted) threadNote(e.message);
  }
  c.following = false;
  setAnswering(c, false);
  if (c === chat) saveChat();
}

// saveChat keeps a visitor's chat with its job in this browser's history.
function saveChat() {
  const root = rootJob();
  const e = root && history.find((h) => h.id === root.id);
  if (!e || e.account) return;
  e.chat = [...chat.items.values()].map((v) => (v.x ? { ...v.it, job: v.x.saved } : v.it));
  saveHistory();
}

async function say(root, text) {
  chat.sending = true;
  $("#submit").disabled = true;
  const c = chat;
  try {
    const job = await api("POST", `/v1/jobs/${encodeURIComponent(root.id)}/messages`, { text, options: jobOptions() });
    if (c !== chat) { // sent, but the reader has opened another chat
      if ($("#input").value.trim() === text) { $("#input").value = ""; autosize(); }
      return;
    }
    $("#input").value = "";
    autosize();
    const images = takeAttachments();
    for (const it of job.chat || []) showItem(it, it === job.chat.findLast((i) => i.type === "user") ? images : undefined);
    c.sent++;
    setAnswering(c, true);
    followChat(root.id);
  } catch (e) {
    if (c !== chat) return;
    threadNote(e.status === 404 ? "The server no longer has this chat, so it can't go on. Start a new one with “New chat”."
      : e.code === "chat_busy" ? "The previous message is still being answered." : e.message);
  } finally {
    c.sending = false;
    renderComposer();
  }
}

function threadNote(msg) {
  thread.append(el("section", { class: "exchange" }, el("p", { class: "chat-note bad" }, msg)));
  thread.scrollTop = thread.scrollHeight;
}

async function stopAnswer() {
  const root = rootJob();
  if (!root) return;
  $("#stop").disabled = true;
  try { await api("POST", `/v1/jobs/${encodeURIComponent(root.id)}/chat/stop`); } catch (e) { threadNote(e.message); }
  $("#stop").disabled = false;
}

// showChat shows the chat of a job just opened.
function showChat(job) {
  for (const it of job.chat || []) showItem(it);
  if (job.chat_busy) { setAnswering(chat, true); chat.shownAt = 0; renderThinking(); }
  if (job.chat_busy || job.chat_waiting) followChat(job.id);
  renderComposer();
}

async function cancelJob(x) {
  try { await api("POST", `/v1/jobs/${encodeURIComponent(x.id)}/cancel`); x.summary.textContent = "Cancel requested…"; }
  catch (e) { x.summary.textContent = e.message; }
}

// ------------------------------------------------------------------ submit

function chosen(selectValue, defaults, offered) {
  if (selectValue && offered.includes(selectValue) && allowed(selectValue)) return selectValue;
  const def = (defaults || "").split(",").map((m) => m.trim()).filter((m) => m && allowed(m) && offered.includes(m));
  if (def.length) return def.join(",");
  return offered.find(allowed) || "";
}

// jobOptions are the settings sent with a job or message; throws if this
// page may use none of the server's models.
function jobOptions() {
  if (!models) throw new Error("The server does not list its models, so this page cannot limit the job to GPT and DeepSeek models. Use the testing page instead.");
  const prover = chosen($("#prover-model").value, models.default_prover, models.provers || []);
  const aux = chosen($("#aux-model").value, models.default_aux, models.aux || []);
  if (!prover || !aux) throw new Error("This server offers no GPT or DeepSeek model.");
  const options = { prover_model: prover, aux_model: aux };
  if ($("#confirm-toggle").checked) options.confirm = true;
  if (models.chat_web) options.chat_web = true;
  if (!settings.split) options.no_split = true;
  if (!settings.explain) options.no_explain = true;
  if (settings.attempts > 0) options.attempts = Number(settings.attempts);
  if (settings.parallel > 0) options.parallel = Number(settings.parallel);
  if (settings.parallelStatements > 0) options.parallel_statements = Number(settings.parallelStatements);
  if (settings.budget > 0) options.budget_usd = Number(settings.budget);
  if (settings.plan) options.plan = settings.plan;
  if (settings.planAttempts > 0) options.plan_attempts = Number(settings.planAttempts);
  return options;
}

async function submit(e) {
  e?.preventDefault();
  const input = $("#input").value.trim();
  if (!input) { $("#input").focus(); return; }
  if (readsInFlight || chat.busy || chat.sending || chat.loading) return; // the button says "Reading…" or "Stop" meanwhile
  if ($("#submit").disabled) return;
  const c = chat;
  if (!models) { await refreshModels(); }
  if (c !== chat) return; // another chat was opened meanwhile
  const root = rootJob();
  if (root) return say(root, input);
  let options;
  try { options = jobOptions(); if (models.chat) options.chat = true; } catch (err) { alertInThread(input, err.message); return; }
  const x = newExchange(input, takeAttachments());
  $("#input").value = "";
  autosize();
  $("#submit").disabled = true;
  try {
    const job = await api("POST", "/v1/jobs", { input, options });
    x.id = job.id;
    if (exchanges.includes(x)) { shownJob = job.id; renderComposer(); }
    remember(job.id, { input, state: job.state || "queued", created: job.created || new Date().toISOString() });
    x.status.textContent = "Queued…";
    refreshJobs();
    follow(x);
  } catch (err) {
    x.status.textContent = err.message;
    x.status.className = "reply-status bad";
  } finally {
    $("#submit").disabled = false;
  }
}

function alertInThread(input, msg) {
  const x = newExchange(input);
  x.status.textContent = msg;
  x.status.className = "reply-status bad";
}

// setLoading shows that the chat id is being loaded, in the thread and in the
// sidebar; returns the note in the thread. Nothing can be sent meanwhile.
function setLoading(c, id, saved) {
  c.loading = id;
  emptyState.hidden = true;
  const name = saved && (saved.title || oneLine(saved.input));
  const box = el("div", { class: "loading", role: "status" }, spinner(), el("span", {}, "Loading chat…"),
    name ? historyTitle(name) : "");
  thread.append(box);
  renderHistory(); renderComposer();
  return box;
}

async function openJob(id) {
  document.body.classList.remove("show-jobs");
  const onScreen = exchanges.find((x) => x.id === id);
  if (onScreen) { onScreen.root.scrollIntoView({ behavior: "smooth", block: "start" }); return; }
  clearThread();
  shownJob = id;
  markCurrentJob();
  const saved = history.find((e) => e.id === id);
  if (saved?.job) { showSaved(saved); return; } // finished: no need to ask the server
  const c = chat; // another one once the reader opens something else
  const box = setLoading(c, id, saved);
  try {
    let job;
    try { job = await api("GET", `/v1/jobs/${encodeURIComponent(id)}`); }
    finally { if (c === chat) { c.loading = null; box.remove(); renderHistory(); renderComposer(); } }
    if (c !== chat) return;
    const x = newExchange(job.input);
    x.id = job.id;
    x.status.textContent = "Loading…";
    follow(x);
    showChat(job);
  } catch (e) {
    if (c !== chat) return;
    if (e.status === 404 && !saved) { alertInThread("", "This chat was deleted, or it belongs to another account."); return; }
    if (e.status === 404) {
      remember(id, { state: saved?.state === "unknown" ? "expired" : saved?.state || "expired" });
      if (saved?.account) { refreshJobs(); alertInThread(saved.input || "", "This chat was deleted."); return; }
      alertInThread(saved?.input || "", "The server no longer has this job (it keeps jobs for a day) and it finished before this page kept results.");
      return;
    }
    alertInThread(saved?.input || "", e.message);
  }
}

// Links to an earlier proof, written by the assistant or shown on a card:
// #proof/<chat>/<job>. Following one opens the chat at that job.
async function openProof() {
  const m = PROOF_LINK.exec(location.hash);
  if (!m) return;
  window.history.replaceState(null, "", location.pathname + location.search); // so the same link works again
  const [, chatId, jobId] = m;
  const find = () => exchanges.find((x) => x.id === jobId);
  if (!find()) await openJob(chatId);
  const x = find();
  if (!x) return;
  x.root.scrollIntoView({ block: "start" });
  x.root.classList.remove("linked");
  void x.root.offsetWidth; // restart the animation
  x.root.classList.add("linked");
}

// showSaved renders a finished job from this browser's history.
function showSaved(entry) {
  const x = newExchange(entry.job.input || entry.input || "");
  x.id = entry.id;
  x.status.textContent = entry.job.splitText || "";
  x.logBtn.hidden = true; // events are not kept
  renderFinal(x, entry.job);
  for (const it of entry.chat || []) showItem(it);
  saveChat(); // showing it saved it piece by piece
  renderComposer();
  // The server may know more, e.g. an answer finished after the page closed.
  const c = chat;
  api("GET", `/v1/jobs/${encodeURIComponent(entry.id)}`).then((job) => {
    if (c !== chat || c.busy || c.following) return;
    showChat(job);
    saveChat();
  }, () => {});
}

// ------------------------------------------------------------------ sidebar, status, models


function markCurrentJob() {
  for (const b of document.querySelectorAll("#job-list .job-open")) {
    b.setAttribute("aria-current", String(b.dataset.id === shownJob));
  }
}

const serverFields = (j) => ({ state: j.awaiting_confirmation ? "awaiting_confirmation" : j.state,
  proved: j.proved, disproved: j.disproved, total: j.total });

// refreshAccountJobs makes the account's entries match the server's list.
// accountJobs says whether the signed-in account's list has been loaded yet.
const accountJobs = { state: login ? "loading" : "", user: undefined, asked: 0 };

async function refreshAccountJobs() {
  const me = login.user?.id, asked = ++accountJobs.asked;
  if (accountJobs.user !== me) { accountJobs.state = "loading"; historyNote(); }
  try {
    const { jobs } = await api("GET", "/v1/jobs?limit=500");
    if (login?.user?.id !== me) return; // signed out meanwhile
    if (asked !== accountJobs.asked) return; // asked again since: this list may lack a new chat
    accountJobs.state = ""; accountJobs.user = me;
    const old = new Map(history.map((e) => [e.id, e]));
    const mine = jobs.map((j) => {
      const e = old.get(j.id) || { id: j.id };
      Object.assign(e, { account: me, input: e.input || j.input, title: j.title || e.title, created: j.created }, serverFields(j));
      delete e.job;
      return e;
    });
    const ids = new Set(jobs.map((j) => j.id));
    // Unfinished visitor entries the account did not take over are gone.
    const rest = history.filter((e) => !e.account && !ids.has(e.id));
    for (const e of rest) if (!e.job) e.state = "expired";
    history = [...mine, ...rest].sort((a, b) => Date.parse(b.created || 0) - Date.parse(a.created || 0));
    saveHistory();
    renderHistory();
  } catch {
    if (asked !== accountJobs.asked || accountJobs.state !== "loading") return; // a list is shown already
    accountJobs.state = "error";
    historyNote();
  }
}

// refreshJobs updates the account's jobs, or a visitor's unfinished history
// entries, from the server, then redraws the sidebar.
async function refreshJobs() {
  renderHistory();
  if (!configured()) return;
  if (login) return refreshAccountJobs();
  const open = history.filter((e) => !e.job && !["expired"].includes(e.state));
  if (!open.length) return;
  try {
    const { jobs } = await api("GET", "/v1/jobs?limit=100");
    const byId = new Map(jobs.map((j) => [j.id, j]));
    for (const e of open) {
      const j = byId.get(e.id);
      if (!j) { e.state = "expired"; continue; }
      Object.assign(e, { input: e.input || j.input, title: e.title || j.title, created: e.created || j.created }, serverFields(j));
    }
    saveHistory();
    renderHistory();
  } catch {}
}

function trashIcon() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  for (const [k, v] of Object.entries({ width: 16, height: 16, viewBox: "0 0 16 16", fill: "none", stroke: "currentColor",
    "stroke-width": 1.5, "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" })) svg.setAttribute(k, v);
  for (const d of ["M2.5 4.5h11", "M6 4.5V3h4v1.5", "M4 4.5l.7 8.5h6.6l.7-8.5", "M6.7 7v4", "M9.3 7v4"]) {
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", d);
    svg.append(path);
  }
  return svg;
}

// forgetJob removes one job: an account's from the server, a visitor's from
// this browser's history (the server keeps that until it expires; a running
// job keeps running).
async function forgetJob(id) {
  const account = history.find((e) => e.id === id)?.account;
  if (account) {
    if (!confirm("Delete this chat and its proofs from your account? This can't be undone.")) return;
    try {
      await api("DELETE", `/v1/jobs/${encodeURIComponent(id)}`);
    } catch (e) {
      if (e.status !== 404) { accountNote(e.code === "job_active" ? "This chat is still working. Stop it first." : "Couldn't delete it: " + e.message); return; }
    }
  }
  history = history.filter((e) => e.id !== id);
  for (const a of [...answered]) if (a.startsWith(id + ":")) answered.delete(a);
  saveHistory();
  if (shownJob === id || exchanges.some((x) => x.id === id)) clearThread();
  if (account) refreshJobs(); else renderHistory(); // a list asked for earlier would still have it
}

// shortTime is "MM-DD HH:MM" in the reader's time zone.
function shortTime(iso) {
  const d = new Date(iso || NaN);
  if (isNaN(d)) return "";
  const p = (n) => String(n).padStart(2, "0");
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

const spinner = () => el("span", { class: "spin", "aria-hidden": "true" });

// historyTitle is a chat's name in the sidebar. The list is redrawn often,
// so titles with math are typeset once and copied.
const typesetTitles = new Map();
function historyTitle(name) {
  const node = el("span", { class: "title" }, name);
  if (!/[\\$^_√≤≥≠=<>²³]/.test(name)) return node;
  if (!typesetTitles.has(name)) {
    richText(node, name.length > 200 ? name.slice(0, 200) + "…" : name, { typed: true, line: true });
    if (!node.querySelector(".katex")) return node; // the libraries are still loading, or no math
    if (typesetTitles.size > 500) typesetTitles.clear();
    typesetTitles.set(name, node);
  }
  return typesetTitles.get(name).cloneNode(true);
}

// historyNote says why the list is empty, or that it is still being loaded.
function historyNote() {
  const note = $("#jobs-note");
  const text = !configured() ? "This page has no server configured."
    : accountJobs.state === "loading" ? "Loading your chats…"
    : accountJobs.state === "error" ? "Couldn't load your chats. Press Refresh to try again."
    : history.length ? "" : "No chats yet.";
  note.hidden = !text;
  note.classList.toggle("bad", accountJobs.state === "error");
  note.replaceChildren(accountJobs.state === "loading" ? spinner() : "", text);
}

function renderHistory() {
  const list = $("#job-list"), focused = list.contains(document.activeElement) ? document.activeElement.dataset.id : null;
  historyNote();
  $("#clear-history").hidden = !history.length;
  list.replaceChildren(...history.map((j) => {
    let sub, cls = "";
    const busy = j.id === chat.loading || j.state === "queued" || j.state === "running";
    if (j.id === chat.loading) sub = "loading…";
    else if (j.state === "awaiting_confirmation") { sub = "waiting for your check"; cls = "warn"; }
    else if (j.state === "queued" || j.state === "running") sub = j.state + "…";
    else if (j.state === "done" && (j.question || j.total === 0)) sub = "answered";
    else if (j.state === "done") {
      sub = `${j.proved ?? "?"}/${j.total ?? "?"} proved` + (j.disproved ? `, ${j.disproved} disproved` : "");
      cls = j.total && (j.proved || 0) + (j.disproved || 0) === j.total ? "ok" : "bad";
    }
    else if (j.state === "expired") { sub = "no longer on the server"; }
    else if (j.state === "unknown" || !j.state) sub = "…";
    else { sub = j.state; cls = "bad"; }
    const when = shortTime(j.created);
    const name = j.title || oneLine(j.input) || j.id;
    return el("li", { class: "job-item" },
      el("button", { type: "button", class: "job-open", "data-id": j.id, title: j.input || j.id, onclick: () => openJob(j.id) },
        historyTitle(name),
        el("span", { class: "sub " + cls }, busy ? spinner() : "", when ? `${sub} · ${when}` : sub)),
      el("button", { type: "button", class: "ghost job-delete", "aria-label": `Delete “${name}” from history`, title: "Delete from history",
        onclick: () => forgetJob(j.id) }, trashIcon()));
  }));
  if (focused) list.querySelector(`.job-open[data-id="${CSS.escape(focused)}"]`)?.focus();
  markCurrentJob();
}

// connected tracks the first successful call to the server: until then
// #conn (shown by the HTML itself, so also before this script runs) says
// the page is still connecting, and after a failure it says why.
let connected = false;

function showConn(state, text) {
  const c = $("#conn");
  if (state === "ok") { connected = true; c.hidden = true; return; }
  c.hidden = false;
  c.className = "conn " + state;
  $("#conn-text").textContent = text;
  $("#conn-retry").hidden = state !== "bad";
}

$("#conn-retry").addEventListener("click", () => {
  showConn("wait", "Connecting to the prover…");
  refreshStatus(); refreshModels(); refreshJobs();
});

setTimeout(() => {
  if (!connected && $("#conn").classList.contains("wait")) {
    $("#conn-text").textContent = "Still connecting… (running the bot check; if this lasts, check that challenges.cloudflare.com isn't blocked)";
  }
}, 8000);

async function refreshStatus() {
  const s = $("#status");
  s.className = "status";
  if (!base()) { s.textContent = "not configured"; showConn("bad", "This page has no server configured."); return; }
  try {
    const st = await api("GET", "/v1/status");
    const u = st.usage || {};
    s.textContent = u.daily_jobs ? `ready · ${Math.max(0, u.daily_jobs - (u.jobs_today || 0))} of ${u.daily_jobs} jobs left today` : "ready";
    s.classList.add("ok");
    showConn("ok");
  } catch (e) {
    s.textContent = e.code === "network" ? "server unreachable" : e.code === "challenge" || e.code === "challenge_failed" ? "bot check failed" : e.message;
    s.classList.add("bad");
    if (!connected) {
      showConn("bad", e.code === "network" ? "Can't reach the prover server. It may be down; try again later."
        : e.code === "challenge" || e.code === "challenge_failed" ? "The bot check didn't pass. " + (e.message || "")
        : "Couldn't connect: " + e.message);
    }
  }
}

const MODELS_KEY = "quod.prover.models";

// refreshModels shows the last known model list at once and replaces it
// with the server's.
async function refreshModels() {
  if (!configured()) { models = null; fillModelSelects(); return; }
  if (!models) {
    try { models = JSON.parse(localStorage.getItem(MODELS_KEY) || "null"); } catch {}
    fillModelSelects();
  }
  try {
    models = await api("GET", "/v1/models");
    try { localStorage.setItem(MODELS_KEY, JSON.stringify(models)); } catch {}
  } catch {}
  fillModelSelects();
}

function renderMemoryTab() {
  $("#tab-memory").hidden = !(login && models?.memory);
  if (!login) { memory = { on: false, lemmas: [] }; if (location.hash === "#memory") location.hash = ""; }
}

function fillModelSelects() {
  $("#tab-mathlib").hidden = !models?.mathlib_search;
  renderMemoryTab();
  $("#attach").hidden = !models?.vision_model;
  fillSelect($("#prover-model"), models?.provers || [], models?.default_prover || "", "chatProver");
  fillSelect($("#aux-model"), models?.aux || [], models?.default_aux || "", "chatAux");
}

// modelLabel drops the provider route: "9router:cx/gpt-6.2-sol" -> "gpt-6.2-sol".
const modelLabel = (m) => m.replace(/^.*[:/]/, "");

function fillSelect(sel, offered, defaults, key) {
  const ok = offered.filter(allowed);
  const def = defaults.split(",").map((m) => m.trim()).filter((m) => m && allowed(m) && offered.includes(m));
  const defLabel = def.length ? `default (${def.length > 1 ? def.map(modelLabel).join(" + ") : modelLabel(def[0])})` : (ok[0] ? `default (${modelLabel(ok[0])})` : "none available");
  sel.replaceChildren(el("option", { value: "" }, defLabel), ...ok.map((m) => el("option", { value: m, title: m }, modelLabel(m))));
  sel.value = ok.includes(settings[key]) ? settings[key] : "";
  sel.disabled = !ok.length;
  sel.onchange = () => { settings[key] = sel.value; saveSettings(settings); };
}

// ------------------------------------------------------------------ settings dialog

const form = $("#settings-form");

function openSettings() {
  for (const [k, v] of Object.entries(settings)) {
    const f = form.elements[k];
    if (!f || f instanceof RadioNodeList) continue;
    if (f.type === "checkbox") f.checked = !!v; else f.value = v;
  }
  $("#settings").showModal();
}

form.addEventListener("submit", (e) => {
  e.preventDefault();
  for (const k of Object.keys(DEFAULTS)) {
    const f = form.elements[k];
    if (!f || f instanceof RadioNodeList) continue;
    settings[k] = f.type === "checkbox" ? f.checked : f.type === "number" ? Number(f.value || 0) : f.value.trim();
  }
  saveSettings(settings);
  $("#confirm-toggle").checked = !!settings.confirm;
  $("#settings").close();
});

$("#close-settings").addEventListener("click", () => $("#settings").close());
$("#open-settings").addEventListener("click", openSettings);

// ------------------------------------------------------------------ images

// An image of the problem is read on the server into text (Markdown with
// LaTeX), which goes into the input box for the user to check and edit
// before proving: the job itself stays text. Images are scaled down first
// and never stored.
const MAX_SIDE = 2000;

async function imageDataURL(file) {
  const bmp = await createImageBitmap(file);
  const scale = Math.min(1, MAX_SIDE / Math.max(bmp.width, bmp.height));
  const canvas = document.createElement("canvas");
  canvas.width = Math.round(bmp.width * scale);
  canvas.height = Math.round(bmp.height * scale);
  const g = canvas.getContext("2d");
  g.fillStyle = "#fff"; // transparent screenshots read better on white
  g.fillRect(0, 0, canvas.width, canvas.height);
  g.drawImage(bmp, 0, 0, canvas.width, canvas.height);
  bmp.close?.();
  return canvas.toDataURL("image/jpeg", 0.9);
}

// Attachments show at once as thumbnails in the composer, with a spinner
// while the vision model reads them; the text then lands in the input box.
// Thumbnails go with the message into the thread (this session only; the
// history keeps text).
let attachments = []; // { url, el, state: "reading" | "done" | "error" }
let readsInFlight = 0;

function attachmentChip(a) {
  const remove = el("button", { type: "button", class: "att-x", "aria-label": "Remove image", onclick: () => {
    a.removed = true;
    attachments = attachments.filter((x) => x !== a);
    a.el.remove();
    URL.revokeObjectURL(a.url);
    updateComposer();
  } }, "×");
  a.el = el("div", { class: "att reading", title: "Reading the image…" },
    el("img", { src: a.url, alt: "Attached image" }),
    el("span", { class: "att-spin", "aria-hidden": "true" }),
    remove);
  $("#attachments").append(a.el);
}

function setAttachment(a, state, title) {
  a.state = state;
  a.el.className = "att " + state;
  a.el.title = title;
}

function updateComposer() {
  const busy = readsInFlight > 0;
  $("#attachments").hidden = !attachments.length;
  renderComposer();
  if (busy) { $("#submit").disabled = true; $("#submit").textContent = "Reading…"; }
}

async function readImages(files) {
  files = [...files].filter((f) => /^image\/(png|jpeg|webp|gif)$/.test(f.type));
  const st = $("#read-status");
  if (!files.length) return;
  if (!models?.vision_model) { st.hidden = false; st.className = "read-status bad"; st.textContent = "This server does not read images."; return; }
  const room = 4 - attachments.length;
  if (room <= 0) { st.hidden = false; st.className = "read-status bad"; st.textContent = "At most 4 images at a time."; return; }
  const batch = files.slice(0, room).map((f) => ({ file: f, url: URL.createObjectURL(f), state: "reading" }));
  for (const a of batch) { attachments.push(a); attachmentChip(a); }
  st.hidden = true;
  readsInFlight++;
  updateComposer();
  try {
    const images = await Promise.all(batch.map((a) => imageDataURL(a.file)));
    const { text } = await api("POST", "/v1/transcribe", { images });
    const kept = batch.filter((a) => !a.removed);
    for (const a of kept) setAttachment(a, "done", "Read into the text box");
    if (kept.length) {
      const box = $("#input");
      box.value = box.value.trim() ? box.value.trimEnd() + "\n\n" + text : text;
      autosize();
      box.focus();
      st.hidden = false;
      st.className = "read-status";
      st.textContent = "Read from the image: check the text, then press Send.";
    }
  } catch (e) {
    for (const a of batch) if (!a.removed) setAttachment(a, "error", "Could not read this image");
    st.hidden = false;
    st.className = "read-status bad";
    st.textContent = e.code === "no_problem" ? "No mathematical statement found in the image." : e.message;
  } finally {
    readsInFlight--;
    updateComposer();
  }
}

// takeAttachments hands the read images to the message being sent.
function takeAttachments() {
  const urls = attachments.filter((a) => a.state === "done").map((a) => a.url);
  for (const a of attachments) if (a.state !== "done") URL.revokeObjectURL(a.url);
  attachments = [];
  $("#attachments").replaceChildren();
  $("#read-status").hidden = true;
  updateComposer();
  return urls;
}

// ------------------------------------------------------------------ wiring

function autosize() {
  const t = $("#input");
  t.style.height = "auto";
  t.style.height = Math.min(t.scrollHeight, window.innerHeight * 0.4) + "px";
  clearTimeout(previewTimer);
  previewTimer = setTimeout(renderPreview, t.value ? 150 : 0);
}

// renderPreview shows the text in the box as it will look, if it has math.
let previewTimer = 0;
function renderPreview() {
  const box = $("#preview"), body = $("#preview-text");
  richText(body, $("#input").value, { typed: true });
  box.hidden = !body.querySelector(".katex");
}

$("#composer").addEventListener("submit", submit);
$("#attach").addEventListener("click", () => $("#image-input").click());
$("#image-input").addEventListener("change", (e) => { readImages(e.target.files); e.target.value = ""; });
$("#input").addEventListener("paste", (e) => {
  const files = [...(e.clipboardData?.files || [])];
  if (files.some((f) => f.type.startsWith("image/"))) { e.preventDefault(); readImages(files); }
});
const composerBox = document.querySelector(".composer-box");
composerBox.addEventListener("dragover", (e) => {
  if ([...e.dataTransfer.items].some((i) => i.type.startsWith("image/"))) { e.preventDefault(); composerBox.classList.add("dragging"); }
});
composerBox.addEventListener("dragleave", () => composerBox.classList.remove("dragging"));
composerBox.addEventListener("drop", (e) => {
  composerBox.classList.remove("dragging");
  if (e.dataTransfer.files.length) { e.preventDefault(); readImages(e.dataTransfer.files); }
});
$("#input").addEventListener("input", () => { if (!readsInFlight) $("#read-status").hidden = true; });
$("#input").addEventListener("input", autosize);
$("#input").addEventListener("keydown", (e) => {
  if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); submit(); }
});
$("#confirm-toggle").checked = !!settings.confirm;
$("#confirm-toggle").addEventListener("change", (e) => { settings.confirm = e.target.checked; saveSettings(settings); });
$("#new-job").addEventListener("click", () => { clearThread(); document.body.classList.remove("show-jobs"); $("#input").focus(); });
$("#refresh-jobs").addEventListener("click", refreshJobs);
$("#clear-history").addEventListener("click", async () => {
  if (login) {
    if (!confirm("Delete every finished chat from your account and this browser's history? This can't be undone.")) return;
    try { await api("DELETE", "/v1/jobs"); } catch (e) { accountNote("Couldn't clear the history: " + e.message); return; }
  } else if (!confirm("Remove every job from this browser's history? The server keeps finished jobs for a day.")) return;
  history = [];
  saveHistory();
  clearThread();
  refreshJobs(); // running jobs of an account stay
});
for (const b of document.querySelectorAll(".example")) {
  b.addEventListener("click", () => { $("#input").value = b.textContent; autosize(); $("#input").focus(); });
}
$("#jobs-toggle").addEventListener("click", () => {
  const open = document.body.classList.toggle("show-jobs");
  $("#jobs-toggle").setAttribute("aria-expanded", String(open));
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && document.body.classList.contains("show-jobs")) {
    document.body.classList.remove("show-jobs");
    $("#jobs-toggle").setAttribute("aria-expanded", "false");
  }
});

$("#sign-out").addEventListener("click", signOut);
document.addEventListener("click", (e) => {
  if (!$("#provider-list").hidden && !$("#signed-out").contains(e.target)) {
    $("#provider-list").hidden = true;
    $("#sign-in").setAttribute("aria-expanded", "false");
  }
});
$("#sign-in").addEventListener("click", () => {
  const m = $("#provider-list");
  m.hidden = !m.hidden;
  $("#sign-in").setAttribute("aria-expanded", String(!m.hidden));
});

$("#stop").addEventListener("click", stopAnswer);

// --------------------------------------------------------- Search Mathlib
//
// A tab of this page (#mathlib), as it needs the page's session. The server
// asks Lean directly; no model is involved.

const MATHLIB_HINTS = {
  name: ["Parts of a theorem's name, in any order. An exact name also finds definitions.", ["odd add", "nat pow mod", "Real.sqrt_nonneg"]],
  goal: ["Lean variables and a claim. Finds a single lemma that proves it; this can take up to 30 seconds.",
    ["(a b : ℤ) (ha : Odd a) (hb : Odd b) : Even (a + b)", "(x y : ℝ) : 2 * x * y ≤ x ^ 2 + y ^ 2"]],
};
const mathlibKind = () => document.querySelector('#mathlib-form input[name="kind"]:checked').value;

function showTab() {
  const tab = { "#mathlib": "mathlib", "#memory": "memory" }[location.hash] || "prover";
  $("#mathlib").hidden = tab !== "mathlib";
  $("#memory").hidden = tab !== "memory";
  document.querySelector(".layout").hidden = tab !== "prover";
  $("#jobs-toggle").hidden = tab !== "prover";
  for (const id of ["prover", "mathlib", "memory"].map((t) => "#tab-" + t)) {
    const current = id === "#tab-" + tab;
    if (current) $(id).setAttribute("aria-current", "page"); else $(id).removeAttribute("aria-current");
  }
  if (tab === "mathlib") $("#mathlib-q").focus();
  if (tab === "memory") loadMemory();
}

// ------------------------------------------------------------------ memory tab
//
// What a signed-in user proved, and is offered to their later proofs.

const sayMemory = (text, bad) => { $("#memory-status").textContent = text; $("#memory-status").className = "mathlib-status" + (bad ? " bad" : ""); };

async function loadMemory() {
  if (!memory.lemmas.length) sayMemory("Loading…");
  try {
    memory = await api("GET", "/v1/memory");
    renderMemory();
  } catch (e) { sayMemory(e.message, true); }
}

function renderMemory() {
  $("#memory-on").checked = memory.on;
  $("#memory-on").disabled = false;
  $("#memory-clear").parentElement.hidden = !memory.lemmas.length;
  const q = $("#memory-q").value.trim().toLowerCase();
  const shown = memory.lemmas.filter((l) => (l.text + " " + l.signature).toLowerCase().includes(q));
  const n = memory.lemmas.length;
  sayMemory(!n ? "Nothing saved yet." : `${q ? `${shown.length} of ${n}` : n} saved${memory.on ? "." : ", not used while this is off."}`);
  $("#memory-list").replaceChildren(...shown.map((l) => el("li", {},
    el("div", { class: "head" },
      el("span", { class: "badge " + BADGE[l.disproved ? "disproved" : "proved"][0] }, l.disproved ? "disproved" : "proved"),
      el("span", { class: "muted small-note" }, new Date(l.created).toLocaleDateString()),
      el("span", { class: "spacer" }),
      el("button", { type: "button", class: "ghost small", onclick: () => { location.hash = `#proof/${l.chat}/${l.job}`; } }, "Open proof"),
      el("button", { type: "button", class: "ghost small danger", "aria-label": "Forget: " + l.text, onclick: () => forget(l) }, "Forget")),
    richText(el("div", {}), l.text, { typed: true }), el("pre", { class: "code" }, l.signature))));
}

async function changeMemory(method, path, body) {
  try { await api(method, "/v1/memory" + path, body); } catch (e) { await loadMemory(); sayMemory(e.message, true); return; }
  await loadMemory();
}

const forget = (l) => changeMemory("DELETE", l ? "/" + l.id : "");

$("#memory-on").addEventListener("change", (e) => { e.target.disabled = true; changeMemory("PUT", "", { on: e.target.checked }); });
$("#memory-q").addEventListener("input", renderMemory);
{
  const b = $("#memory-clear"); // asks once more in place, without a dialog
  const reset = () => { b.textContent = "Forget all"; delete b.dataset.sure; };
  b.addEventListener("click", () => {
    if (!b.dataset.sure) { b.dataset.sure = "1"; b.textContent = `Forget all ${memory.lemmas.length}?`; setTimeout(reset, 5000); return; }
    reset(); forget();
  });
}

function renderMathlibHint() {
  const [text, examples] = MATHLIB_HINTS[mathlibKind()];
  $("#mathlib-hint").replaceChildren(text + " Try ", ...examples.flatMap((x, i) => [i ? " or " : "",
    el("button", { type: "button", class: "link-button", onclick: () => { $("#mathlib-q").value = x; searchMathlib(); } }, el("code", {}, x))]), ".");
}

async function searchMathlib(e) {
  e?.preventDefault();
  const q = $("#mathlib-q").value.trim(), kind = mathlibKind();
  const status = $("#mathlib-status"), list = $("#mathlib-list"), go = $("#mathlib-go");
  if (!q || go.disabled) return;
  const say = (text, cls = "") => { status.textContent = text; status.className = "mathlib-status " + cls; };
  go.disabled = true;
  list.replaceChildren();
  $("#mathlib-ask").hidden = true;
  say("Searching…");
  const waiting = setTimeout(() => { if (!$("#challenge").hidden) say("Complete the bot check on the Prover tab first."); }, 4000);
  try {
    const r = await api("GET", "/v1/mathlib?" + new URLSearchParams({ kind, q }));
    const n = r.lemmas.length;
    say(r.message || (r.proof ? `Lean proves it with: ${r.proof}` : `${n + (r.more || 0)} found${r.more ? `, showing ${n}, shortest names first. Add parts to narrow it down.` : "."}`));
    list.replaceChildren(...r.lemmas.map((l) => el("li", {},
      el("div", { class: "head" },
        el("a", { href: "https://leanprover-community.github.io/mathlib4_docs/find/?pattern=" + encodeURIComponent(l.name) + "#doc",
          target: "_blank", rel: "noopener noreferrer", title: "Open in the Mathlib documentation" }, l.name),
        copyButton(() => l.name, "Copy name")),
      el("pre", {}, l.type))));
  } catch (err) {
    say(err.message, "bad");
  } finally {
    clearTimeout(waiting);
    go.disabled = false;
    const ask = $("#mathlib-ask");
    ask.hidden = false;
    ask.onclick = () => {
      location.hash = "";
      clearThread();
      $("#input").value = kind === "name" ? `Which Mathlib lemmas are about "${q}"?` : `Which Mathlib lemma helps to prove this?\n\`${q}\``;
      submit();
    };
  }
}

$("#mathlib-form").addEventListener("submit", searchMathlib);
$("#mathlib-form").addEventListener("change", renderMathlibHint);
window.addEventListener("hashchange", () => { showTab(); openProof(); });
renderMathlibHint();
showTab();

fillModelSelects();
renderAccount();
renderHistory();
loadProviders();
finishSignIn().finally(() => { refreshStatus(); refreshJobs(); refreshModels(); openProof(); });
