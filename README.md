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
| `-no-auto` | off | skip the automation tactics tried alongside the LLM |
| `-formalize-attempts` | 3 | Lean-rejected formalizations before giving up (server: same flag) |
| `-no-plan`, `-plan-first` | off | no outline stage / start with outlines (see [docs/how-it-works.md](docs/how-it-works.md); server: `-no-plan`) |
| `-plan-attempts`, `-step-attempts` | 3, 4 | outlines per statement; proof attempts per outline step |
| `-step-model` | first stage's model | model that proves outline steps (e.g. a cheap one) |
| `-stmt-timeout` | 0 (none) | time limit for proof search per statement; when it runs out the next statement starts (server: same flag) |
| `-no-name-hints` | off | no "did you mean" names for unknown identifiers (server: also `-names-cache DIR`) |
| `-budget` | 0.50 | USD cap for the run/session |
| `-workers` | 1 | warm Lean workers (each job gets a fresh one; use 2 with `-i`) |
| `-sandbox` | `bwrap` | Lean isolation: `bwrap` or `none` (trusted input only) |
| `-sandbox-mem`, `-sandbox-tasks` | `10G`, 256 | per-worker memory and process/thread limits |
| `-confirm`, `-no-split`, `-no-explain`, `-json`, `-timeout`, `-lean-dir`, `-env` | | see `-h` |

Model setup: `PROVER_MODEL` searches for proofs, `AUX_MODEL` splits, formalizes,
back-translates and explains; both are `PROVIDER:MODEL` (`deepseek`, `9router`,
`openai`, `anthropic`, `claude-cli`). Details: [docs/models.md](docs/models.md).

Benchmark results and the comparison protocol: [`docs/benchmarks.md`](docs/benchmarks.md). A suite of 36 problems, five tiers from warm-up to recent olympiad shortlist problems plus four geometry tiers, is in `bench/problems/`, with fixed Lean statements for all of them in `bench/problems_in_lean/`. `bench/chat/` tests the chat assistant.

## Documentation

| | |
|---|---|
| [docs/models.md](docs/models.md) | providers, model lists and rotation, effort mapping |
| [docs/server.md](docs/server.md) | HTTP API, job options, access keys and sessions, the web client (`frontend/`), running as a systemd service |
| [docs/how-it-works.md](docs/how-it-works.md) | project structure and the pipeline: split, formalization, proof search ladder, disproof, outlines, explanation |
| [docs/security.md](docs/security.md) | sandboxing Lean and the independent verifier |
| [docs/benchmarks.md](docs/benchmarks.md) | benchmark suite, protocol and results |
