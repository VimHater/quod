# quod server

Natural-language math statements in, machine-checked Lean 4 proofs out.
An LLM formalizes each statement and writes proofs; the server
compiles them against Mathlib and feeds compiler errors back until a proof
verifies. Clients only see results.

Try it: **https://vimhater.github.io/quod/prover/** (benchmarks at
https://vimhater.github.io/quod/benchmarks/).

```
statement(s) ─► split ─► formalize ─► Lean checks statement ─► back-translate ─► (confirm)
                                                                                     │
          explanation ◄─ verified ◄─ Lean checks proof ◄─ LLM writes proof ◄─────────┘
                                          │  errors (structured, with goals)
                                          └──────────► LLM fixes proof (repeat)
```

## Setup

Needs Go ≥ 1.26 (the pure-Go SQLite driver requires it).

```sh
# 1. Lean toolchain, Mathlib (+ prebuilt cache), REPL, axiom checker, smoke tests
scripts/bootstrap.sh

# 2. Models and API keys
cp .env.example .env    # then set PROVER_MODEL, AUX_MODEL and the provider keys

# 3. Build
go build -o bin/prove ./cmd/prove
go build -o bin/server ./cmd/server
go build -o bin/quod-admin ./cmd/quod-admin
```

`bootstrap.sh` is idempotent; rerun it after changing versions. Lean,
Mathlib and REPL are pinned to the same release in `lean_env/lakefile.toml`
and `lean_env/lean-toolchain`. Keep them in sync.

## Usage

```sh
./bin/prove "For all positive reals a, b: a/b + b/a >= 2."
./bin/prove -i -v                 # interactive: Lean stays loaded between inputs
./bin/prove -confirm "..."        # approve or correct each formalization first
echo "..." | ./bin/prove -json    # machine-readable result
```

| Flag | Default | |
|---|---|---|
| `-i` | off | prompt repeatedly (`\` continues a line, `:q` quits, Ctrl-C cancels a job) |
| `-v` | off | show Lean feedback for failed attempts |
| `-model`, `-aux-model` | `PROVER_MODEL`, `AUX_MODEL` | prover and formalizing models (see below) |
| `-effort` | (ladder) | run a single stage at this effort (`none`, `low`, `high`, `max`) instead of the ladder |
| `-attempts`, `-parallel` | (per stage) | if set, override attempts per session and sessions in every stage |
| `-parallel-statements` | 3 | independent statements proved at once; `1` = in order, each seeing every earlier one (server: job option, capped at 3) |
| `-sequential-stages` | off | start each stage only after the previous one ended, instead of once all its sessions failed their first attempt |
| `-no-auto` | off | skip the automation tactics tried before the LLM |
| `-formalize-attempts` | 3 | Lean-rejected formalizations before giving up (server: same flag) |
| `-no-plan`, `-plan-first` | off | no outline stage / start with outlines (see How it works; server: `-no-plan`) |
| `-plan-attempts`, `-step-attempts` | 3, 4 | outlines per statement; proof attempts per outline step |
| `-step-model` | first stage's model | model that proves outline steps (e.g. a cheap one) |
| `-stmt-timeout` | 0 (none) | time limit for proof search per statement; when it runs out the next statement starts (server: same flag) |
| `-no-name-hints` | off | no "did you mean" names for unknown identifiers (server: also `-names-cache DIR`) |
| `-budget` | 0.50 | USD cap for the run/session |
| `-workers` | 1 | warm Lean workers (each job gets a fresh one; use 2 with `-i`) |
| `-sandbox` | `bwrap` | Lean isolation: `bwrap` or `none` (trusted input only) |
| `-sandbox-mem`, `-sandbox-tasks` | `10G`, 256 | per-worker memory and process/thread limits |
| `-confirm`, `-no-split`, `-no-explain`, `-json`, `-timeout`, `-lean-dir`, `-env` | | see `-h` |

### Models and providers

Models are named `PROVIDER:MODEL`. `PROVER_MODEL` searches for proofs;
`AUX_MODEL` splits input, formalizes, back-translates and explains. Set them
in `.env` or override them with `-model` / `-aux-model`.

| Provider | Example | Configure | Notes |
|---|---|---|---|
| `deepseek` | `deepseek-flash`, `deepseek:deepseek-v4-pro` | `DEEPSEEK_API_KEY` | bare `deepseek-*` ids work too |
| `9router` | `9router:cx/gpt-6.2-sol` | `NINEROUTER_BASE_URL`, `NINEROUTER_API_KEY` | OpenAI-compatible gateway; prices unknown, counted as $0 |
| `openai` | `openai:gpt-6.2` | `OPENAI_API_KEY` (`OPENAI_BASE_URL`) | prices unknown, counted as $0 |
| `anthropic` | `anthropic:claude-opus-5-5` | `ANTHROPIC_API_KEY` (`ANTHROPIC_BASE_URL`) | Claude API: streaming, adaptive thinking, native tools |
| `claude-cli` | `claude-cli:opus` | logged-in `claude` CLI | bills your personal subscription: `prove`, or a server only you use with `-allow-claude-cli` |

Defaults: prover `deepseek-flash`; aux `deepseek-flash`, or the prover model
when DeepSeek is not configured. Formalization quality matters as much as
the prover: a weak aux model can produce statements that are false or
unprovable as written.

A comma-separated list rotates between models, e.g. for development
`PROVER_MODEL=deepseek-v4-pro,claude-cli:opus,9router:cx/gpt-6.2-sol`:
parallel proof sessions take the next model in turn and keep it for the
whole session; auxiliary calls rotate per call.

`claude-cli` runs each call as `claude -p` with the same model, effort,
adaptive thinking and 64K output cap as the `anthropic` provider. The CLI
still adds a few things the API client does not send (an Agent SDK identity
line, account and environment context) and tools are described in the
prompt instead of passed natively, so results can differ slightly from the
API.

Effort maps per provider: `none` becomes `low` for Claude (thinking cannot
be turned off) and is left to the model's default on OpenAI-compatible
endpoints; `max` becomes `high` there.

Benchmark results and the comparison protocol: [`docs/benchmarks.md`](docs/benchmarks.md). A suite of 31 problems, five tiers from warm-up to recent olympiad shortlist problems plus three geometry tiers, is in `bench/problems/`, with fixed Lean statements for all of them in `bench/problems_in_lean/`.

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

Job options: `confirm`, `budget_usd`, `attempts`, `parallel`, `parallel_statements`, `no_split`, `no_explain`,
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
    (1 h). A session acts as the key named by `-session-key`: its limits,
    origins and jobs, looked up on every request, so revoking that key ends
    its sessions at once. The key's own secret is never handed out. The
    check must be solved on a page of one of the key's origins. Sessions
    live in memory (a restart ends them; the page asks again) and each try
    counts against the client IP's unauthenticated rate limit.
  - Keys live in a SQLite database (`-db`, default `quod.db`, mode 0600) as
    SHA-256 hashes only. Every request is checked against the database, so
    a created or revoked key takes effect on the next request, without a
    restart. `quod-admin` and the server can use the database at the same
    time.
  - `-auth none` disables authentication, for local development only.
  - Login (OAuth) can be added later as another authenticator; jobs and
    budgets only see the caller's identity.

  ```sh
  go build -o bin/quod-admin ./cmd/quod-admin
  bin/quod-admin keys create --name alice --daily-budget 2   # prints the key once
  bin/quod-admin keys create --name web --models gpt,deepseek --daily-budget 10 --daily-jobs 30 \
    --origins https://user.github.io > /dev/null   # sessions only: nobody needs the secret
  bin/quod-admin keys list
  bin/quod-admin keys revoke alice
  bin/quod-admin db backup quod-backup.db    # consistent copy while the server runs (mode 0600)
  ```
- **Storage:** jobs live in memory, are kept for 24 h, and are lost on restart.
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
  that key's limits and jobs, so the sidebar lists only the jobs started from
  this browser. Jobs are listed on the left;
  each job is a message and a reply with one card per statement (live status,
  Lean statement, meaning, proof, explanation, kernel check), the event log on
  demand, confirmation in place, and the Lean file to download. Messages,
  back-translations and explanations render as Markdown with LaTeX
  (marked + DOMPurify + KaTeX; the explain and back-translation prompts ask
  for that format). The chat history is kept in the browser (localStorage,
  up to 100 jobs): finished jobs reopen from there after the server has
  forgotten them. Each entry is named by a short title the splitter gives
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

## Project structure

```
cmd/prove/            CLI driver for the pipeline
cmd/server/           HTTP API server
cmd/quod-admin/       access key management
internal/
  lean/               Lean source
    repl.go             one REPL process: JSON protocol, timeouts, env cache
    pool.go             warm worker pool, recycling and replacement
    snapshot.go         content-addressed environments (incremental checking)
    check.go            proof/statement layout, verdict (axiom check)
    forbidden.go        rejects sorry/axiom/#eval/... in model output
    messages.go         diagnostics and error classification
    feedback.go         error rendering for the LLM (carets, goals)
    names.go            declaration-name index, "did you mean" search, name dump
    namecache.go        name index cache (~/.quod/names)
  llm/                LLM source
    client.go           DeepSeek / OpenAI-compatible client, retries, keep-alive handling
    anthropic.go        Claude API client (official SDK)
    claudecli.go        Claude Code CLI client (prove only)
    providers.go        PROVIDER:MODEL routing, PROVER_MODEL / AUX_MODEL
    pricing.go          cost estimation (peak/off-peak)
    prompts.go          system prompts
    tasks.go            split, formalize, back-translate, prove sessions, explain
    extract.go          code/signature extraction from replies
  pipeline/           orchestration: statement chaining, repair loop, events, confirm hook
  jobs/               job manager: queue, limits, budgets, event log, confirm hand-off
  server/             HTTP handlers, SSE, auth middleware
  auth/               principals, access key store (SQLite)
  dotenv/             .env loader
lean_env/             Lake project: Mathlib + REPL + Harness
  Harness/AxiomCheck.lean   #harness_axioms command
  Harness/Names.lean        #harness_dump_names (name hints)
scripts/bootstrap.sh  environment setup
scripts/client.sh     example API client (shell)
frontend/             GitHub Pages site: prover/ (chat), benchmarks/, testing/ (temporary)
```

## How it works

- **Several statements.** The input is split into statements, and the
  splitter also says which earlier statements each one uses ("hence",
  part (b) building on part (a); when unsure it lists them). A statement
  starts once those have finished, and only they (the proved ones) are in
  its Lean environment and prompt; statements that use nothing run in
  parallel, up to `-parallel-statements` (default 3) at a time.
  Confirmation prompts still come one at a time. At the end the proved
  statements are put in order into one Lean file; one proved without some
  earlier statement in scope is re-checked there (two parallel proofs can
  clash, e.g. on a helper lemma name) and fails if it does not check.
  With `-parallel-statements 1`, or a split without dependency
  information, statements run in order and each sees every earlier one.

- **Statements given in Lean.** If the input is exactly one Lean
  declaration (`theorem`/`lemma`/`example`, binders, `: <prop>`, optionally
  `:= <proof>`, possibly in a lean code fence), it is not split or
  formalized: after the forbidden-construct scan, Lean's own check decides
  whether it is valid, and if Lean rejects it the statement fails with
  Lean's error rather than being formalized as prose. The theorem is renamed
  `stmt_1`, a given proof is ignored, and there is no faithfulness check
  (`given` in the statement). Used for the fixed benchmark statements in
  `bench/problems_in_lean/`.
- **Faithfulness check.** After Lean accepts a formalization and it is
  back-translated, one more aux-model call compares the original text with
  the theorem, the formalizer's notes and the back-translation. A change of
  meaning (a dropped or added condition, a changed number or question) sends
  it back to the formalizer once with the differences; if they remain, the
  statement goes on with them as warnings. Modelling choices a reader should
  confirm ("grouped data is represented by class midpoints") are kept as
  `checks`. The back-translation also opens with a one-sentence `back_summary`
  ("In short: ...") before the exact reading, and the explanation ends with a
  short walkthrough of what the Lean proof does (`walkthrough`, not checked by
  Lean). Off with `Options.NoFaithCheck`.
- **Disproof.** A false statement can never be proved, so alongside the
  proof search the pipeline also tries to prove its negation, `theorem
  stmt_k_false : ¬ (∀ <binders>, <prop>)`: Mathlib's `plausible` tests the
  statement on random small values (a counterexample it finds becomes a hint
  and adds a session), a few tactics (`decide`, `norm_num`, `push_neg;
  norm_num`, ...) try the negation, then one session of the first stage's
  model (3 attempts) asks for an explicit counterexample. It uses up those
  attempts unless the statement is proved first. If it succeeds the statement is `disproved` (event
  `disproved`): the proof search stops, `negation` holds the negated
  signature and `proof` its proof, which is re-checked independently and
  included in the Lean file; the explanation says why the statement is false,
  and a disproved answer shows as wrong. A disproved statement is never a
  lemma for later ones. Off with `-no-disprove` / job option `no_disprove`.
- **Language.** Statements keep the language they were written in. The
  formalizer names it (`language` in the statement), and the notes, answer,
  rejection reason, back-translation and explanation are written in it; the
  back-translation still sees only the Lean statement, plus the language to
  answer in.
- **Computations.** A request to compute, solve or find something exact
  ("compute 2^100 mod 7", "find all real x with ...", "the least n such
  that ...") is formalized as a theorem stating the answer the formalizer
  worked out (`2 ^ 100 % 7 = 2`, a solution set, `IsLeast`), so the answer
  is verified exactly when the proof is; a wrong answer fails to prove. The
  answer is reported separately (`answer` in the statement, "Answer:" in the
  clients). Decimal approximations are not accepted.
- **Unsuitable input.** The formalizer may decline a statement instead of
  formalizing it: a famous open problem (P vs NP, the Riemann hypothesis,
  Collatz, twin primes), something without an exact statement or answer (a
  numerical approximation, a simulation, a request for code), or a
  statement about notions Mathlib does not define and that cannot be
  written out in the statement (e.g. complexity classes). The statement gets status `rejected` with the reason
  (event `rejected`) and is not attempted, at the cost of one formalizer
  call; the other statements of the input go on. Being hard or possibly
  false is not a reason to reject.

- **Proof search.** First, automation: `omega`, `decide`, `norm_num`,
  `simp`, `positivity`, `linarith`, `nlinarith`, `aesop` and `exact?` are
  tried directly in Lean, with no LLM cost. If `exact?` succeeds, the term it
  found becomes the proof. Then the model works up a ladder of stages, each
  racing parallel sessions (propose → Lean check → feedback). Most proofs
  are a session's first attempt, so once every session of a stage has
  failed its first attempt the next stage starts alongside it
  (`-sequential-stages` waits for the stage to end instead). The first
  proof from any stage wins and stops the rest; failed proofs are shared
  across sessions:

  | stage | effort | tools | sessions × attempts |
  |---|---|---|---|
  | `fast` | `none` | – | 6 × 2 |
  | `tools` | `none` | ✓ | 2 × 3 (≤ 16 tool calls each) |
  | `deep-tools` | `high` | ✓ | 2 × 3 |

  Choose your own ladder with `-stages` (presets: `fast`, `tools`,
  `tools-low`, `think`, `deep`, `deep-tools`).

  **Stuck sessions.** A model that keeps resubmitting one failing idea
  wastes attempts, and its own earlier replies anchor it. So in a session:
  - an exact repeat of a failed proof is not re-checked and, twice per
    session, not charged as an attempt (shown as `repeated (free)`);
  - an attempt is *stuck* if it is an exact repeat, nearly the same proof
    as the previous one (≥ 80% of tokens) failing with the same error
    kinds, a proof that leaves a `sorry`/`admit` (the model gave up on
    a step), or one that uses forbidden syntax (e.g. `set_option
    maxHeartbeats` to get around a timeout);
  - after 2 stuck attempts the conversation restarts with a summary of the
    approaches tried and a different direction (e.g. "they all relied on
    `nlinarith`; ..."), at most twice per session (`restarted` event);
  - stuck again after that, the session ends early (`gave_up` event) and
    its remaining attempts are not spent; the ladder moves on.

  **Proof outlines.** If the ladder finds no proof (or first, with
  `-plan-first`), the prover (on the last stage's model and effort) writes
  an outline: a complete proof whose hard facts are left open as
  `have name : P := by sorry` steps, anywhere in the proof (after `intro`,
  `obtain`, inside case branches). Lean checks the outline as written,
  accepting the sorries and reporting the open goal at each one, so a step
  sees everything in scope at its position, `let`-bound names included.
  Each step is then proved on its own, all in parallel: a few cheap
  automation tactics, then one session on the first stage (`-step-model`
  to use another model). A step proof is checked by putting it in place of
  its sorry, the other steps still open, and re-checking the outline; its
  errors are reported against the step's own lines. Steps that fail go
  back to the outline conversation with their errors, so it can split,
  correct or replace them. A proved step is reused when a revised
  outline keeps it: as is if its goal is unchanged, and after one Lean
  re-check in its new place if only its context changed (same statement,
  but steps were added or renamed before it). When every step is proved, the proofs are
  filled in and the result is checked against the original statement like
  any other proof (and re-checked independently at the end).

  **Tools** let the model use Lean while it works instead of guessing:
  - `search_lemmas` finds theorems by name fragments (`#harness_search`);
  - `check_name` shows a lemma's exact statement;
  - `find_lemma` runs `exact?` on a sub-goal;
  - `check_proof` compiles a candidate proof and returns errors and goals.
    It accepts `sorry` placeholders and lists the open goal at each one, but
    a proof with `sorry` is never verified. A passing `check_proof` ends the
    search.

  Arguments are validated before they become Lean code: single line,
  bounded length, and the forbidden-syntax filter still applies.

  Why: on easy goals, a thinking model spends most of its time (3–20k
  tokens, a minute or more per attempt) second-guessing Mathlib lemma names
  it cannot look up. With tools and no thinking, `3 ∣ n³ − n` went from
  about 4 minutes to about 25 s. Every attempt records its stage, model,
  effort, token counts and tool calls, and long generations stream
  `thinking… N tokens` progress events.

- **Incremental checking.** Each worker imports Mathlib once at startup
  (seconds). Every check after that runs against the loaded environment
  (milliseconds). Environments are named by a hash of the code that built
  them, so any worker can rebuild a missing one, and proved statements are
  never re-elaborated for later ones.
- **Verification.** The model writes only the tactic body. The server
  assembles `theorem <name> <signature> := by <body>` and appends
  `#harness_axioms <name>`. A proof counts only if there are no errors and no
  `sorry`, and the axiom check passes at that exact line, using only
  `propext`, `Classical.choice` and `Quot.sound`.
- **Formalizing.** The aux model gets the rules in the system prompt plus
  short topic hints chosen by keywords (geometry: `EuclideanGeometry.angle`,
  `midpoint`, non-collinearity, convex-hull interiors; processes and
  games: step relations and `Relation.ReflTransGen`; "determine/find"
  problems: `IsGreatest`/`IsLeast`), sent in the user message so the system
  prompt stays cacheable. When Lean rejects a statement, the retry shows
  each error under the offending line with a caret, hints for known
  pitfalls (`⟪⟫` notation, a value where a type is expected, `let`
  definitions) and similar names for unknown identifiers. After 2
  rejections the remaining attempts (`-formalize-attempts`, default 3)
  use the prover model if it is a different one.
- **Faithfulness.** The Lean statement is back-translated to English by a
  call that never sees the original text. With `-confirm` you check the two
  match before any proving happens.
- **Model output.** Replies are normalized before Lean sees them: a copied
  feedback gutter (`12 | `) is stripped; a restated theorem header is
  dropped; leading helper lemmas (plain `theorem`/`lemma` only, scanned
  like proofs) are placed before the theorem, so the final file, the axiom
  audit and the independent re-check include them; a reply that is an
  explanation instead of Lean is not checked (`no_code`, counted as stuck);
  a term proof written where tactics go is retried as `exact (...)`. JSON
  replies (statement splitting) with LaTeX backslashes are repaired.
- **Feedback.** Lean errors are classified (unknown identifier, unsolved
  goals, tactic failure, ...) and rendered under the offending proof line,
  with the goal state before the failing tactic. For an unknown identifier
  the feedback also lists up to 5 existing declarations with similar names
  and their signatures (right lemma in another namespace first, then shared
  name parts, then spelling). The name index comes from
  `#harness_dump_names`, run once per Lean setup in a one-shot sandboxed
  Lean process that may write only its own temporary directory (about
  3 min with Mathlib, in the background; until it is ready there are no
  hints). It is cached in `~/.quod/names/`, keyed by the Lean project,
  imports, toolchain and dependency pins.
  Errors whose message hides the cause get a one-line hint, only when they
  occur (API changes newer than the models: `inner ℝ x y` instead of
  `inner x y`; `⟪x, y⟫_ℝ` needs `open scoped InnerProductSpace in` before
  the tactic). Of Lean's warnings only deprecations are passed on (at most
  3; Lean names the replacement); linter and unused-variable warnings stay
  out of the prompt. The axiom check's own error after a broken proof
  ("unknown constant") is dropped as noise.

## Security

Lean can run arbitrary code at elaboration time (`#eval`, custom
elaborators, `unsafe`), and users can steer what the LLM writes, so every
Lean process is treated as running hostile code. Defenses, outermost first:

1. **One process per job.** A job leases fresh workers and they are killed
   when it ends, never reused (`lean.Lease`). Warm spares hide the ~3 s
   startup. Mathlib's 5 GB of `.olean` files are shared through the page
   cache, so each extra worker costs ~0.5 GB of private memory.
2. **Sandbox per process** (`-sandbox bwrap`, the default), using
   bubblewrap and a systemd user scope:
   - fresh user, pid, net, ipc and uts namespaces, so there is no network
   - toolchain and `lean_env` mounted read-only, so nothing persistent can be
     tampered with (e.g. `Harness.olean`)
   - a private tmpfs `/tmp`, and no other host paths except `/usr`
   - cgroup limits: `MemoryMax` (no swap) and `TasksMax`
3. **Scrubbed environment.** Lean only sees `LEAN_*`, a toolchain-only
   `PATH` and `LD_LIBRARY_PATH`, and `HOME=/tmp`. API keys never reach it.
4. **Independent final verification** (`-verify`, on by default). The
   in-job check runs next to the job's own code, which could shadow it.
   So when a job finishes, three fresh sandboxes re-derive the result
   (`internal/lean/verify.go`, ~30 s):
   - compile the confirmed statements alone (`theorem stmt_n <sig> := sorry`,
     only `import Mathlib`), and separately compile the job's final file;
   - `leanchecker` re-checks every declaration of the job in Lean's kernel;
   - `harness_verify` (`lean_env/HarnessVerify.lean`) runs no job code. It
     checks that each `stmt_n` is a theorem whose type is identical to the
     separately compiled statement, so notation or instance tricks don't
     count. It walks the dependency closure for axioms, allowing only
     `propext`, `Classical.choice` and `Quot.sound`, without trusting
     Lean's cached axiom data. And it rejects any imported module outside
     the read-only toolchain, Mathlib or Harness locations.

   A proof the verifier rejects becomes `failed`. If verification cannot
   run, the statement is `unverified`, never `proved`.
5. **Forbidden-syntax filter** (`forbidden.go`) and the in-job axiom check.
   These give fast feedback during attempts; they are not a security
   boundary.

`internal/lean/sandbox_test.go` checks each channel against a live sandbox:
secrets, host files, `/proc`, writes to `lean_env`, network, task limits,
`/tmp` shared between workers, worker reuse, and optionally a memory bomb.

Requirements: `bwrap` with unprivileged user namespaces, and a systemd user
session for the limits. On a headless server run
`loginctl enable-linger $USER`.

Not covered: a kernel-level escape from the namespaces. Add gVisor or a
microVM for public deployments.
