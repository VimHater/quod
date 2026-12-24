# How it works

Project layout and the proving pipeline in detail. Back to the [README](../README.md).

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
  jobs/               job manager: queue, limits, budgets, event log, confirm hand-off;
                      chat.go: the assistant answering questions about a job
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

## Pipeline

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

- **Results of earlier jobs** (`Options.Earlier`, used by the chat). The Lean
  file of each earlier job is loaded under the new statements in a namespace
  of its own, so its `stmt_1` is `job_ab12cd.stmt_1` to the prover. It is
  part of the new Lean file: the final re-check covers the lemmas' proofs
  too, and the file stands on its own. The formalizer sees the earlier
  statements to choose the same types, but a formalization naming one is
  sent back. An earlier file that no longer loads is left out, and the job
  goes on without it.

- **Lemma memory** (`Options.Memory`, `pipeline/memory.go`). Once Lean has
  accepted a statement, `#harness_concepts` lists the constants it mentions.
  Each stored lemma is scored by the concepts it shares with the statement,
  weighted by how rare they are in Mathlib (`pipeline/concepts.txt`), over
  all concepts of the two. The best five scoring at least 0.3 are loaded like
  results of earlier jobs; the same statement always comes first. This is
  deterministic, but only a heuristic for what helps: it can miss a useful
  lemma or offer a useless one, and Lean checks the proof either way. When a
  proof is found it is checked again with only the lemmas it names, and only
  those go into the Lean file. After a Mathlib upgrade, regenerate
  `concepts.txt`; stored lemmas that no longer load are skipped.

- **Web search** (`Options.WebModel`; job option `web`, offered with
  `-web-model`). When a proof search has run for 20 s, a model that can search
  the web (GPT through 9router, which needs no search key) looks for a
  published solution of the problem. What it finds is written up as notes,
  with the pages it used. Two sessions that know the notes start at once
  (stage `web`), and every later attempt and outline gets them too. They are
  only a hint: the proof is checked like any other. If the attempt that
  succeeded knew them, the statement's `research.web.used` is set and the page
  shows the sources. The statement is sent to the search provider, so a
  job has to ask for it; the page does not. Benchmarks on published problems measure this feature
  as finding the solution, not as proving ability.
- **Research** (`Options.Research`, `pipeline/research.go`; off by default,
  `-research` or job option `research`). When a proof search has run for 20 s,
  one more model call looks for Mathlib lemmas the proof could use: by the
  constants in their statements, by name, or with `exact?`. The search by
  constants uses an index of all theorems that Lean writes once
  (`#harness_dump_theorems`, cached in `~/.quod/names`); it runs on this
  server and is ranked without a model. After at most 14 lookups or 100 s the
  model names up to 8 lemmas and a proof idea. Lemmas that do not exist are
  dropped and the others are shown with Lean's own statement. Lookups run on
  Lean workers of their own (`-research-workers`, default 2), so they do not
  wait for proof checks. Every attempt
  and outline that starts later gets these notes; no attempt waits for them.
  A statement's `research` holds what was found and which lemmas the final
  proof names; an attempt's `informed` says whether it had notes.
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

- **Early start.** The proof search starts as soon as Lean accepts the
  statement, while it is still being translated back and compared with the
  text. If that comparison sends the statement back, the search is stopped
  and its attempts are dropped (only their cost remains); its events are
  shown once the statement is accepted. With `confirm` it waits for your
  answer instead.

- **Proof search.** Automation (`omega`, `decide`, `norm_num`, `simp`,
  `positivity`, `linarith`, `nlinarith`, `aesop` and `exact?`) is tried
  directly in Lean, alongside the model's first stage: it rarely succeeds,
  so the model does not wait for it. If `exact?` succeeds, the term it
  found becomes the proof. The model works up a ladder of stages, each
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

  OpenAI-compatible providers (9router, OpenAI) are not sent `none`: the
  model thinks as much as it does by default, shown as `model-default`.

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

  **Repair.** A long proof that Lean rejects is often nearly right: most of
  it compiles and a few steps do not. While the sessions go on, up to two such
  proofs at a time are repaired (at least 12 lines, at most 8 errors, no parse
  error; fewest errors first). Each broken step is replaced by a `sorry`, as
  small as the positions Lean reports allow: the proof of one `have`, else the
  rest of the block from the tactic that failed. This is repeated until the
  rest compiles. Each gap (at most 5) is then proved on its own from its goal
  by automation and two short sessions (stage `repair:gap1`, ...), in a copy
  of the proof with the finished facts blanked so that checks are quicker. The
  pieces are put together and the whole proof is checked like any other (stage
  `repair`). If one gap cannot be proved the repair is dropped. A job can turn
  this off with `no_repair`.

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

## Chat about a job

The first message of a chat goes straight to the pipeline. If the splitter
finds that it is a question and not something to prove, the assistant answers
it instead. Each later one is
answered by the prover model at `low` effort, in a loop: the model either
answers, or calls `prove` (starts a normal job in the background) or `read_job`, and then
sees the results. When the jobs an answer started have finished, the model is
called again to report on them (`jobs/chatproofs.go`). It can also search Mathlib and run Lean code on a worker of its own
(`lean.Scratch`, `jobs/chatlean.go`). After 12 model calls it has to answer without tools. It sees the
newest messages that fit in about 60 kB and a short card per job (status,
Lean statement, proof, explanation, last error), not the event logs. Job
results reach it marked as coming from the server, and it is told to call
something proved only if a job says so. Its text is still unchecked; the
proof cards show what Lean accepted.
