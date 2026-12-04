// Server used by the public prover page.
//
// The page holds no access key. After a Cloudflare Turnstile check, the
// server's POST /v1/session issues an hour-long token that acts as the
// server-side "web" key (GPT/DeepSeek only, $10 and 30 jobs per day, this
// origin only; see docs/server.md, "Sessions for a public page").
//
// turnstileSiteKey is public (it identifies the Turnstile widget); the
// matching secret key lives only on the server (QUOD_TURNSTILE_SECRET).
window.QUOD_CONFIG = {
  server: "https://urmama.tail9f7acd.ts.net",
  turnstileSiteKey: "0x4AAAAAAGfIlWAY-GOfw-Qp",
};
