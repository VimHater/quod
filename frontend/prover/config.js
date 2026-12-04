// Server and access key used by the public prover page.
//
// The key is public by design: anyone can read it from this file. The server
// limits it, not this page (quod-admin keys create --name web --models
// gpt,deepseek --daily-budget 10 --daily-jobs 30). If it is abused, revoke it
// on the server (quod-admin keys revoke web) and put a new one here.
window.QUOD_CONFIG = {
  server: "https://urmama.tail9f7acd.ts.net",
  key: "",
};
