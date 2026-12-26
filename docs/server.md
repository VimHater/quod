# HTTP server, web client and deployment

Back to the [README](../README.md).

## HTTP server

```sh
./bin/server -addr 127.0.0.1:8080        # loads Lean once, then serves jobs
```

| Endpoint | |
|---|---|
| `POST /v1/jobs` | `{"input": "...", "options": {...}}` → 202 + job view |
| `GET /v1/jobs` | job summaries, newest first |
| `GET /v1/jobs/{id}` | full job state (`?detail=full` adds Lean feedback) |
| `GET /v1/jobs/{id}/events` | SSE progress stream; resume with `Last-Event-ID` or `?after=N` |
| `POST /v1/jobs/{id}/confirm` | `{"stmt": 1, "accept": true}` or `{"stmt": 1, "correction": "..."}` |
| `POST /v1/jobs/{id}/cancel` | cancel a queued or running job |
| `GET /v1/status` | your key's usage today (spend, remaining budget, active jobs) and server load |
| `GET /v1/models` | the default prover and aux models and the others a job may choose (and `vision_model` if this caller may send images) |
| `POST /v1/transcribe` | `{"images": ["data:image/png;base64,..."]}` (1-4 PNG/JPEG/WebP/GIF, 5 MB each) → `{"text": ...}`: the problem in the images as Markdown with LaTeX, for the client to check and send as a job; 422 `no_problem` if there is none. Needs `-vision-model` (or `VISION_MODEL`), e.g. `9router:cx/gpt-6.2-sol`; charged like a job's LLM calls, and a key with a daily job cap gets 3 readings per job |
| `GET /healthz`, `GET /readyz` | public; liveness and readiness only (`{"ready": true}`), no stats |

Job options: `confirm`, `budget_usd`, `attempts`, `parallel`, `parallel_statements`, `no_split`, `no_explain`, `no_repair`,
`prover_model`, `aux_model`, and for proof outlines `plan` (`after` = when
the ladder fails, `first`, `off`; empty = server default, `after` unless the
server runs with `-no-plan`), `plan_attempts` (clamped to 5),
`step_attempts` (clamped like `attempts`) and `step_model` (one of the
offered provers, or a list to rotate). `GET /v1/models` also reports
`default_plan` and the limits.

Clients may pick a job's prover and aux model only from what the operator
offers: the defaults (`PROVER_MODEL`, `AUX_MODEL`) plus
`-allowed-provers` / `-allowed-aux` (or `ALLOWED_PROVERS` / `ALLOWED_AUX`),
comma-separated single models, e.g.
`-allowed-provers anthropic:claude-opus-5-5,deepseek-v4-pro`. The models of
a rotating default are offered individually. A job may ask for one offered
model or a comma-separated list of them to rotate through (prover: one per
proof session; aux: one per call). Anything else is rejected with 400. Models whose prices are unknown count as $0, so job
and daily budgets do not limit them; the server warns at startup.
Job states: `queued → running ⇄ awaiting_confirmation → done | failed | canceled`.

```sh
ID=$(curl -s localhost:8080/v1/jobs -H 'Content-Type: application/json' \
  -d '{"input": "For all real x, x^2 >= 0."}' | jq -r .id)
curl -N localhost:8080/v1/jobs/$ID/events      # live progress
curl -s localhost:8080/v1/jobs/$ID | jq        # result
```

Example client (bash + curl + jq) with live progress, confirmations at the
terminal, reconnect on dropped streams, and Ctrl-C to cancel:

```sh
scripts/client.sh prove "For all real x, x^2 >= 0."
scripts/client.sh prove --confirm -v "1) ... 2) ..."
scripts/client.sh models                                  # models you may choose
scripts/client.sh prove --prover anthropic:claude-opus-5-5 --aux deepseek-v4-pro "..."
scripts/client.sh prove --prover claude-cli:opus,deepseek-v4-pro "..."   # rotate two provers
scripts/client.sh prove --plan first --step-model deepseek-v4-flash "..."  # outline first, cheap steps
scripts/client.sh list | watch ID | result ID | status ID | cancel ID
scripts/client.sh -r prove "..." | jq -c 'select(.type=="attempt")'   # --raw: server JSON as-is
```

With `-r`/`--raw`, each command prints the server's JSON unchanged.
`prove` and `watch` print one JSON object per line: the submitted job,
every event, then the final job. Error bodies go to stderr, with exit
status 1.

Pick the server with `-s URL` before the command (for example
`scripts/client.sh -s http://127.0.0.1:18080 list`) or with `PROVER_URL`
(default `http://127.0.0.1:8080`). The access key is read from `QUOD_KEY`,
`-k FILE`, or `~/.config/quod/key`.

- **Limits:** `-max-running`, `-max-queued` (429 when full), `-job-budget`,
  `-max-job-budget`, `-daily-budget`, `-job-timeout`, `-stmt-timeout`. Input is capped at 8 KB
  and 10 statements. Per client:

  | limit | default | flag |
  |---|---|---|
  | requests without a valid key, per client IP | 20/min, burst 10; once exhausted, keys are not checked | `-rate-unauth` |
  | requests per key | 120/min, burst 30 | `-rate-key` |
  | queued + running jobs per key | 2 | `-max-jobs-per-key` |
  | open event streams per key | 8 | `-max-streams-per-key` |

  A limited request gets 429 with `Retry-After`.
- **Behind a reverse proxy** (e.g. Cloudflare Tunnel), set
  `-trusted-proxies 127.0.0.1,::1`. The client IP is then taken from
  `CF-Connecting-IP` or `X-Forwarded-For`, but only when the direct peer is a
  trusted proxy; otherwise those headers are ignored so clients cannot spoof
  them. Each request is logged with a request id (also returned as
  `X-Request-ID`), client IP and key name, never the key itself.
  Server-wide stats are logged once a minute.
- **Auth off only locally:** `-auth none` refuses to start on anything but a
  loopback address.
- **Access keys** (`-auth keys`, the default): every `/v1` request needs
  `Authorization: Bearer qk_...`, a key issued by the server's admin.
  - Clients never handle the DeepSeek key; the service pays for LLM calls.
  - Each key sees and controls only its own jobs; other jobs look like 404.
  - A key can have its own daily budget, a daily job cap (429
    `daily_job_limit`) and a model allowlist: name patterns such as
    `gpt,deepseek`. A restricted key's `/v1/models` lists only its models,
    a job without models gets the server defaults narrowed to them, and a
    job naming another model gets 403 `model_not_allowed`. Spending and job
    counts are kept in memory, so a restart resets them.
  - A key can be locked to browser origins (`--origins
    https://user.github.io`): requests whose `Origin` header does not match
    get 403 `origin_not_allowed`, so other sites cannot use it from their
    visitors' browsers. Scripts outside a browser can send any `Origin`, so
    this is a speed bump, not a secret.
  - **Sessions for a public page** (`-session-key web`, with the Cloudflare
    Turnstile secret key in `QUOD_TURNSTILE_SECRET`): `POST /v1/session
    {"turnstile_token": ...}` checks the token with Cloudflare and returns
    `{"token": "qs_...", "expires_at": ...}`, valid for `-session-ttl`
    (1 h). A session acts as the key named by `-session-key`: its limits
    and origins, looked up on every request, so revoking that key ends its
    sessions at once, and all visitors share its daily job and spending
    counters. Each visitor owns only their own jobs, under an anonymous id
    (`anon:...`): the response's `owner_ticket`, sent back as
    `owner_ticket` with the next `POST /v1/session`, keeps that id across
    sessions. The key's own secret is never handed out. The check must be
    solved on a page of one of the key's origins. Sessions and tickets live
    in memory (a restart ends them, like the jobs; the page asks again) and
    each try counts against the client IP's unauthenticated rate limit.
  - **Signing in with GitHub or Google** (`-user-key user -public-url
    https://host`, with `QUOD_GITHUB_CLIENT_ID`/`QUOD_GITHUB_CLIENT_SECRET`
    and/or `QUOD_GOOGLE_CLIENT_ID`/`QUOD_GOOGLE_CLIENT_SECRET`): optional
    for the page's visitors. A signed-in user gets the limits and origins
    of the key named by `-user-key`, counted for them alone, and owns their
    jobs as `github:<id>` or `google:<id>`. Only the provider's user id and
    display name are stored (no e-mail address is requested), besides the
    jobs themselves (see Storage below). The page
    sends the browser to `GET /v1/auth/{provider}/start` with its own URL
    (`return_to`, which must be on a `-cors-origins` origin) and the SHA-256
    of a random verifier; the provider sends it back through
    `/v1/auth/{provider}/callback`, which returns to the page with a
    one-time code in the URL fragment; `POST /v1/auth/exchange {code,
    verifier}` then returns a login token (`ql_...`, valid `-login-ttl`, 30
    days), stored hashed in the database and sent as a bearer token. `POST
    /v1/auth/logout` ends it; `GET /v1/me` says who the caller is. No
    cookies are used, so the page and the API can be on different sites.
    `quod-admin users list|disable|enable` manages users; disabling signs
    them out at once, and revoking the `-user-key` key stops every
    signed-in user.

    Registering the apps (the callback URL is
    `<public-url>/v1/auth/<provider>/callback`):
    - GitHub: Settings → Developer settings → OAuth Apps → New OAuth App.
      Homepage: the page's URL; callback:
      `https://host/v1/auth/github/callback`.
    - Google: Google Cloud console → APIs & Services → Credentials → Create
      credentials → OAuth client ID → Web application; authorized redirect
      URI: `https://host/v1/auth/google/callback`. The consent screen needs
      only the `openid` and `profile` scopes.
  - Keys live in a SQLite database (`-db`, default `quod.db`, mode 0600) as
    SHA-256 hashes only. Every request is checked against the database, so
    a created or revoked key takes effect on the next request, without a
    restart. `quod-admin` and the server can use the database at the same
    time.
  - `-auth none` disables authentication, for local development only.

  ```sh
  go build -o bin/quod-admin ./cmd/quod-admin
  bin/quod-admin keys create --name alice --daily-budget 2   # prints the key once
  bin/quod-admin keys create --name web --models gpt,deepseek --daily-budget 10 --daily-jobs 30 \
    --origins https://user.github.io > /dev/null   # sessions only: nobody needs the secret
  bin/quod-admin keys create --name user --models gpt,deepseek --daily-budget 2 --daily-jobs 20 \
    --origins https://user.github.io > /dev/null   # limits of each signed-in user
  bin/quod-admin users list
  bin/quod-admin keys list
  bin/quod-admin keys revoke alice
  bin/quod-admin db backup quod-backup.db    # consistent copy while the server runs (mode 0600)
  ```
- **Storage:** jobs live in memory, are kept for 24 h, and are lost on restart.
  Signed-in users' jobs are also stored in the database (`-db`), complete
  with their event log, until the user deletes them; the newest 500 per user
  are kept. Jobs a visitor started move to the account when they sign in
  (the page sends its `owner_ticket` with `POST /v1/auth/exchange`); other
  visitors' and access keys' jobs are never stored. A job cut off by a crash
  shows as failed after the restart.
- **Chat about a job:** `POST /v1/jobs/{id}/messages {"text": ...,
  "options": {...}}` asks about a job's result or for a variant. A model (the
  job's prover model at `low` effort) answers, and may start further jobs
  with its `prove` tool and read them with `read_job`. Those run in the
  background: the user can go on writing, and when all jobs of an answer have
  finished the assistant writes once more, about their results (its item has
  them in `after`), and takes the next step if the request needs one, up to 6
  answers in a row. Jobs beyond the owner's active-job limit wait for a slot,
  at most 4. The chat belongs to
  that first job: the same id and owner, stored and deleted with it; jobs
  started from it carry its id as `parent`, count against the usual limits,
  and are not in `GET /v1/jobs`. The job's view has the `chat` (items `user`,
  `assistant`, `job`, `note`, `search`, `lean`), `chat_busy` (an answer is
  being written) and `chat_waiting` (jobs are to be reported on); `GET
  /v1/jobs/{id}/chat/events` streams the items as SSE, each again as a whole
  when it changes, until the answer is finished and no job is left to report
  on (`?state=1` adds `state` events with `answering`, sent when an answer
  begins or ends); `POST /v1/jobs/{id}/chat/stop` stops the answer being
  written and the jobs it started, not those of earlier answers. What the assistant writes is not checked
  by Lean; only jobs are. There is no limit on messages yet, beyond the daily
  LLM budgets.
- **Building on earlier results:** the assistant can pass a new job the ids
  of finished jobs of the same chat (`uses` of its `prove` tool, at most 5).
  Their proved and disproved statements that passed the re-check become
  lemmas for the prover. A statement's `lemmas` lists those its proof
  names, with the `chat` and `job` that proved them. Jobs of other chats
  can be named only if they are in the user's memory. See [how it works](how-it-works.md#pipeline).
- **Memory search:** with memory on, the assistant can search the user's saved
  statements (`search_memory`; chat items of type `memory`). Results are
  ranked by the words they share with the query, rare words counting more; no
  model is involved. The job ids found also work in `read_job` and `uses`.
- **Links to earlier proofs:** every job result the assistant reads has a link
  `#proof/CHAT/JOB`, also for lemmas from memory, and the assistant is told to
  copy it when it mentions that result. The page opens the chat at that job.
  Only the owner of a chat can open it.
- **Lemma memory** (signed-in users): statements a job settles are stored
  with their Lean code, and related ones are offered as lemmas to the proofs
  of the user's later jobs. No model decides which: see
  [how it works](how-it-works.md#pipeline). Not stored are statements that
  failed the re-check, repeats, and those one of the standard tactics proves.
  `GET /v1/memory` returns `{"on", "lemmas": [...]}`, `PUT /v1/memory
  {"on": false}` turns it off (nothing is used or added, what is stored
  stays), `DELETE /v1/memory/{id}` forgets one lemma and `DELETE /v1/memory`
  all. It is on by default. Deleting a chat deletes its lemmas; at most 1000
  are kept per user. Visitors and access keys have none, so the test sets run
  without it.
- **A question as input:** with `"chat": true` in the options (the page sets
  it; `GET /v1/models` has `chat` when the server supports it), a job whose
  input is a question instead of something to prove ends without statements,
  with `question: true`, and the assistant answers it in the job's chat. It
  does not count against the daily job limit. The splitter decides, so
  statements are not slowed down (with `no_split` it costs one short model
  call). Without the option every input is proved, as before.
- **Lean for the assistant:** it can also search Mathlib (`search_mathlib`)
  and run short Lean code (`run_lean`: computing, testing small cases,
  checking pasted code), at most 8 times per answer and 30 s each. This uses
  separate workers (`-chat-workers`, default 1, about 0.5 GB of RAM of its own
  each; 0 turns it off; `-chat-sandbox-mem`, default 4G), so it never holds up
  jobs; when all are busy for 20 s the assistant is told so. The code runs in
  the same sandbox as jobs (no network, read-only files, memory limit). IO,
  metaprogramming and axioms are refused, and the worker is thrown away after
  each run. The code and Lean's answer appear in the chat. Code without errors
  is not a proof on record: only jobs are re-checked and count as proved.
- **Search Mathlib:** `GET /v1/mathlib?kind=name&q=odd+add` finds theorems
  whose name contains every part (at most 30, shortest names first; an exact
  name also finds definitions); `kind=goal` with a Lean statement such as
  `(a b : ℤ) (ha : Odd a) (hb : Odd b) : Even (a + b)` finds a single lemma
  that proves it (`exact?`). The answer has `lemmas` (`name`, `type`), `more`,
  `proof` and, when there is nothing to show, `message`. No model is involved.
  It uses the chat's Lean workers, so it is off with `-chat-workers 0`
  (`GET /v1/models` has `mathlib_search`); at most 2 searches run at once per
  client. The page has it as the "Search Mathlib" tab.
- **Web search:** with `-web-model 9router:cx/gpt-6.2-sol` a job can ask
  (`"web": true`) for a search of the web for a published solution, which
  starts when its proof search has run for 20 s (see
  [how it works](how-it-works.md)). It needs no search key: the model's
  provider searches. Only GPT through 9router can do it, and the statement
  leaves the server. `GET /v1/models` has `web_search`. The page does not use
  it: it did not help on published problems (see [benchmarks](benchmarks.md)).
- **Web search by the assistant:** with `-web-model` and `"chat_web": true` in
  the options of a job or message, the chat assistant can look things up on
  the web, for example where a problem comes from (`search_web`, at most 3
  times per answer; chat items of type `web`, whose `output` is Markdown with
  links). The proof search is not affected. Only the assistant's question
  leaves the server. `GET /v1/models` has `chat_web`; the page then always
  asks for it.
- **Pictures:** the assistant can draw with `draw_figure` (geometry and graphs
  of functions), `draw_graph` (nodes and edges) and `draw_chart` (bars), at
  most 4 per answer. It describes the picture; the server computes the
  coordinates (`internal/figure`), so constructed points such as an
  orthocenter are exact, and the page draws them (`frontend/prover/figure.js`).
  The model's text is never run as code. Chat items of type `figure`: `text`
  is the caption, `output` the figure as JSON. Lean does not check pictures,
  and the page says so.
- **Questions about a running proof:** messages can be sent while the chat's
  jobs run. The assistant sees its progress: stages started, failed
  attempts, proofs being repaired with their open goals, and the last events.
- **Research:** the search of Mathlib during hard proofs (`-research`, or
  `"research": true` in a job) looks things up on `-research-workers` (default
  2, about 0.5 GB of RAM each; 0 = the job's own worker).
- **Deleting:** `DELETE /v1/jobs/{id}` deletes one finished job of the
  caller, `DELETE /v1/jobs` all of them; an active job gives `409
  job_active` (cancel it first).
- **Shutdown:** on Ctrl-C or SIGTERM the server stops accepting jobs, waits
  `-grace` for running ones, cancels the rest, then exits.

## Web client

`frontend/` is the GitHub Pages site, published at
https://vimhater.github.io/quod/, one directory per page (plain HTML/CSS/JS,
no build, shared look in `frontend/site.css`); the site root redirects to
the prover.

- `frontend/prover/`: the prover as a chat, with no connection settings and
  no key. `frontend/prover/config.js` holds the server and the public
  Turnstile site key; the page passes the (usually invisible) bot check and
  gets an hour-long session acting as the server's `web` key (GPT and
  DeepSeek only, $10 and 30 jobs per day, this origin only). Visitors share
  that key's limits; each sees only their own jobs. "Sign in" (shown when
  the server offers it) signs in with GitHub or Google for limits of one's
  own. The sidebar lists the account's chats, or for a visitor those
  started from this browser. The first message of a chat is a proof job, or a
  question the assistant answers, and the next ones go on from there (see "Chat about a job"); a line under
  the input says that only proof cards are verified by Lean. Each job is a reply with one card per statement (live status,
  Lean statement, meaning, proof, explanation, kernel check), the event log on
  demand, confirmation in place, and the Lean file to download. Messages,
  back-translations and explanations render as Markdown with LaTeX
  (marked + DOMPurify + KaTeX; the explain and back-translation prompts ask
  for that format). Math a person typed without delimiters, such as `n^5 - n`
  or `2√(ab)`, is typeset too (`frontend/prover/mathtext.js`), and the input
  box shows a preview when its text has math. A signed-in user's jobs are listed from and reopened on
  the server, on any device; signing out removes them from the page. A
  visitor's chat history is kept in the browser (localStorage, up to 100
  jobs): finished jobs reopen from there after the server has forgotten
  them. Each entry is named by a short title the splitter gives
  the input (`title` on the job), and can be deleted with its trash icon. A picture of the problem can be attached, pasted or
  dropped on the input box (when the server has a vision model): it is
  scaled down, read on the server into text, and put in the box to check
  and edit before proving. Images are not kept.
- `frontend/benchmarks/`: the summary and suite results from
  `docs/benchmarks.md` (static; update both together).
- `frontend/testing/`: a temporary testing page that does what `client.sh`
  does, with every model and option: tick the prover and aux models (one
  pins it, several rotate, none = server default), and set confirm, split,
  explanations, attempts, parallel, budget, Lean feedback (`-v`) and raw
  output (`--raw`).

The testing page asks for the server URL and your own access key (kept for
the tab only, unless you choose to remember it on the device).

- **Publish:** `.github/workflows/pages.yml` deploys `frontend/` to GitHub Pages
  on every push that touches it. One-time setup: repository Settings → Pages
  → Source: GitHub Actions.
- **Allow the page's origin on the server**, or the browser blocks its
  requests: `-cors-origins https://<user>.github.io` (exact origins,
  comma-separated). Pre-flight requests are answered before auth and rate
  limits, and cookies are never allowed. The key travels only in the
  `Authorization` header.
- **Try it locally:** `python3 -m http.server 8000 -d frontend` (prover at `/prover/`, testing page at
  `/testing/`) and run the server
  with `-cors-origins http://localhost:8000`.

## Running as a service

`deploy/quod-server.service` is a systemd **user** unit. It assumes the
checkout is at `~/quod-server` and starts at boot (lingering), restarting
on failure:

```sh
mkdir -p ~/.config/systemd/user
cp deploy/quod-server.service ~/.config/systemd/user/
echo 'QUOD_ADDR=100.x.y.z:8080' > ~/.config/quod-server.env   # optional; default 127.0.0.1:8080
loginctl enable-linger "$USER"
systemctl --user daemon-reload
systemctl --user enable --now quod-server
```

```sh
systemctl --user start|stop|restart|status quod-server
journalctl --user -u quod-server -f          # logs
systemctl --user disable --now quod-server   # stop and don't start at boot
```

Update: `git pull && scripts/bootstrap.sh && go build -o bin/server ./cmd/server && systemctl --user restart quod-server`.


```sh
go test ./internal/...                                          # unit tests (no Lean, no API)
LEAN_INTEGRATION=1 go test -v ./internal/lean/                  # real Lean: REPL, sandbox escapes, verifier vs. cheats (~8 min)
LEAN_INTEGRATION=1 LEAN_SANDBOX_MEMTEST=1 go test -v -run TestSandbox ./internal/lean/   # + memory bomb (needs >10 GB free)
DEEPSEEK_LIVE=1 go test -v -run TestLive ./internal/llm/        # real API (< $0.01)
ANTHROPIC_LIVE=1 go test -v -run TestAnthropicLive ./internal/llm/   # Claude API (needs ANTHROPIC_API_KEY)
CLAUDE_LIVE=1 go test -v -run TestClaudeCLILive ./internal/llm/      # claude CLI subscription
OPENAI_LIVE=1 go test -v -run TestOpenAILive ./internal/llm/         # OpenAI API: efforts, JSON, tool call (OPENAI_LIVE_MODEL, default gpt-5.4-nano)
```
