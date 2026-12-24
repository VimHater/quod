# Benchmarks

Results of running the prover on fixed problems, and the protocol for future
comparisons. Raw logs live next to this file under `docs/benchmarks/`.

## Conventions

- **Prover** is the model that searches for proofs; **aux** is the model
  that splits the input, formalizes it in Lean, back-translates and explains
  (`PROVER_MODEL` / `AUX_MODEL`, see [models](models.md)).
- **Solved** means the proof passed the independent re-check (kernel
  re-check + axiom audit: only `propext`, `Classical.choice`, `Quot.sound`).
- **Cost** is what the harness counted. DeepSeek models are billed per call.
  Claude Opus 5.5 ran on a subscription and is reported at API list-price
  estimates; GPT models ran on a subscription and count as $0. Neither
  subscription is billed per call.
- **Time** is wall-clock for the whole run, including Lean startup (≈ 5-30 s)
  and the final re-check.

## Summary

| Problem set | Prover / aux | Result | Time | Notes |
|---|---|---|---|---|
| Suite tiers 1-4 (20 classic problems) | GPT-6.2-sol / GPT-6.2-sol | **20/20** | 16m42s | all in the `fast` stage |
| Suite tier 5 (IMO 2025 Shortlist, 5 problems) | GPT-6.2-sol / GPT-6.2-sol | **5/5** | 30m26s | A2 needed the `tools` stage (16 min); after bb59608 A2 took 3m24s and N5 3m40s |
| Baseline on fixed Lean statements, tiers 1-5 (25) | GPT-6.2-sol / GPT-6.2-sol | **25/25** | 32m06s | 4fd87a3; proof search only; A2 7m26s |
| Baseline, geometry tiers g1-g3 (6) | GPT-6.2-sol / GPT-6.2-sol | **5/6** | 7m47s + 10m + 50m10s | all but IMO 2026 P2 in the fast stage within 2.5 min; IMO 2026 P2 failed at 50 min |
| Baseline, geometry tier g4 (5 IMO problems) | GPT-6.2-sol / GPT-6.2-sol | **5/5** | 20m48s | all in the fast stage, 3-7 min each; classic problems, likely seen in training |
| IMO 2026 P1 (2 parts) | Claude Opus 5.5 / DeepSeek Flash | **2/2** | 4m14s-4m37s | fastest; $0.54-0.87 at list price |
| IMO 2026 P1 | GPT-6.2-sol / various | **2/2** (1/2 with a false formalization) | 7m27s-14m24s | GPT-6.1-sol: 2/2 in 20m26s |
| IMO 2026 P1 | DeepSeek V4 Pro / DeepSeek Flash | 0/2 | 60m (timeout) | wrong lemma names |
| IMO 2026 P2 (geometry) | GPT-6.2-sol / GPT-6.2-sol | **1/1** | 37m19s | `tools` stage, ~460-line complex-coordinates proof |
| IMO 2026 P2 | Claude Opus 5.5 / Claude Opus 5.5 | 0/1 | stopped | budget stop and cancels |

Takeaways:

- **Classic problems measure recall, not search.** GPT-6.2-sol solves all
  20 classic suite problems (tiers 1-4) on a first or second `fast` attempt.
  Most have public Lean proofs (Mathlib's `Archive`, compfiles).
- **Recent problems are harder but still solved.** Tier 5 (confidential
  until July 2026) took 45-123 s of model time per winning attempt instead
  of 2-42 s.
- **Geometry is the real gap.** IMO 2026 P2 took 37 minutes, tool use and a
  coordinate bash; the suite has no geometry yet.
- **The aux model matters.** A weak formalizer produced a false statement
  (P1 run 4) or no valid statement at all (P2 run 3).

### First-token delay of GPT-6.2-sol (2026-12-12)

The GPT runs above show 0 thinking tokens, but the model was reasoning:
for OpenAI-compatible providers the `fast` stage's effort `none` is not
sent, so the model's default applies, and 9router does not report
reasoning tokens. One proof request (g4-01, 3,503 input tokens), streamed:

| `reasoning_effort` sent | Calls at once | First text | Whole reply | Output tokens |
|---|---|---|---|---|
| (not sent, as today) | 1 (2 runs) | 60-67 s | 88-105 s | 4,333-5,083 |
| (not sent, as today) | 7 | 46-70 s | 79-104 s | 3,746-5,093 |
| `low` | 1 (2 runs) | 12-15 s | 48-50 s | 2,326-2,426 |
| `none` | 1 (2 runs) | 11-12 s | 41-47 s | 1,967-2,246 |
| `none` | 7 | 4-15 s | 36-43 s | 1,509-2,061 |

Parallel calls are not slower than a single one, so nothing is queueing.

### Low effort in the fast and tools stages (2026-12-12)

The same ten tier 5 and g4 statements with effort `low` sent instead of
nothing (so also for the disproof and the back-translation), on a local
machine, d6193bc, no outlines, 10 minutes of proof search per problem. The
baselines are the 2026-12-04 and 2026-12-05 runs on urmama. One run each;
times are from the start of the `fast` stage to the proof. Log:
[`benchmarks/2026-12-12-effort/low.log`](benchmarks/2026-12-12-effort/low.log).

| Problem | Model default (baseline) | `low` |
|---|---|---|
| t5-01 A1 | 81 s | 59 s |
| t5-02 A2 | 416 s (tools) | 415 s (tools) |
| t5-03 N1 | 107 s | 109 s |
| t5-04 N4 | 120 s | 162 s |
| t5-05 N5 | 205 s | 389 s (tools) |
| g4-01 | 119 s | 90 s |
| g4-02 | 103 s | 43 s |
| g4-03 | 133 s | 160 s |
| g4-04 | 357 s | **not proved** in 10 min |
| g4-05 | 211 s | 562 s (tools) |

`low` solved 9/10, and those nine took 1,987 s against 1,495 s: replies come
in about half the time, but more of them fail. The model's default stays.

### Timed ladder, not adopted (2026-12-12)

Tried and dropped: `tools` started after 20 s and `deep-tools` after 90 s at the latest, or
sooner if the stage before failed or looked stuck; `fast` unchanged (6×2,
model-default effort). Same machine, limits and baselines as the `low` run;
one run each, so differences of this size are within run-to-run variance.
Log: [`benchmarks/2026-12-12-ladder/ladder.log`](benchmarks/2026-12-12-ladder/ladder.log).

| | Baseline | Timed ladder |
|---|---|---|
| Tier 5 + g4, solved | 10/10 | 9/10 (g4-04 not proved in 10 min) |
| Proof search, the 9 both solved | 1,495 s | 1,642 s |
| LLM calls, all 10 | 138 | 439 |
| Five easier problems (t2-02, t3-01, t3-05, t4-02, t4-05) | 144 s | 156 s |

The earlier starts did not help: 13 of the 14 proofs still came from `fast`
(A2 from `tools`, as in the baseline). On hard problems a first `tools`
reply can take as long as two `fast` rounds (5 minutes on g4-04), so it
rarely gets there first. The timers always came first, so the stuck rule
never started a stage.

## Problem sets

### Suite

IMO problems take tens of minutes and dollars per run, so they are bad for
comparing changes. `bench/problems/` holds 25 problems in five tiers, one
plain-text problem per file:

| Tier | Level | Problems |
|---|---|---|
| `t1` | warm-up, one short proof each | odd sum = n², a² + b² ≥ 2ab, 7 ∣ 8ⁿ − 1, squares mod 4, n² even ⇒ n even |
| `t2` | AMC / textbook, a few steps or an answer to find | (a+b)(b+c)(c+a) ≥ 8abc, 30 ∣ n⁵ − n, n + 1 ∣ n² + 1 (find n), √(x+3) = x + 1 (find x), Σ 1/k² ≤ 2 − 1/n |
| `t3` | easy olympiad | IMO 1959 P1, IMO 1964 P1(b), Nesbitt, f(x) + 2f(1 − x) = x² (find f), three of five integers sum to a multiple of 3 |
| `t4` | harder olympiad: a key idea, several steps | IMO 1977 P6 (f(n+1) > f(f(n)) ⇒ f = id), IMO 1988 P6 (Vieta jumping), IMO 1995 P2 (inequality with abc = 1), ISL 2002 A1 (find f with f(f(x)+y) = 2x + f(f(y)−x)), IMO 2005 P4 (find n coprime to every 2ⁿ+3ⁿ+6ⁿ−1) |
| `t5` | recent, not public before July 2026: IMO 2025 Shortlist (released after IMO 2026) | A1 quadratic solitaire (answer (a, b) = (1, −2)), A2 sunshine cost (answer 75), N1 (prove), N4 (answer f(n) = −n), N5 (answer 3·2⁶⁷⁵) |
| `g1` | geometry, one or two steps | midline MN = BC/2, Thales (angle in a semicircle) |
| `g2` | geometry, a computation or a classic fact | median length (Apollonius), reflection of the orthocenter in a side lies on the circumcircle |
| `g3` | geometry, hard | nine-point circle, IMO 2026 Problem 2 |
| `g4` | olympiad geometry (IMO P1/P2/P4/P5 level; 5/5 in the 2026-12-05 baseline) | IMO 2008 P1 (six points concyclic), IMO 2009 P2 (OP = OQ from a tangency), IMO 2012 P5 (MK = ML), IMO 2013 P4 (X, Y, H collinear), IMO 2014 P4 (BM and CN meet on the circumcircle) |

Tiers 1-4 and `g4` are classic problems, likely in the models' training data; most
have public Lean proofs. Tier 5 takes the IMO 2025 Shortlist problems that
were not IMO 2025 contest problems (those were public from July 2025); the
shortlist stayed confidential until IMO 2026. The answers are listed here,
not in the problem files, to check formalizations against. Source:
[IMO 2025 Shortlist](https://www.imo-official.org/assets/documents/problems/2025/IMO2025SL.pdf).

Pass a problem to the client (or `cmd/prove`) directly:

```sh
scripts/client.sh prove -v --no-explain --prover 9router:cx/gpt-6.2-sol - < bench/problems/t2-03-divides-square.md
for f in bench/problems/t1-*.md; do scripts/client.sh prove --no-explain - < "$f"; done
```

Tier 1 should be solved in the `fast` stage by any capable prover; a change
that loses one there is a regression.

**Fixed Lean statements.** `bench/problems_in_lean/` holds every problem as a Lean
theorem (`:= by sorry`): the 25 non-geometry ones are the formalizations of
the 2026-12-03 suite run, reviewed as faithful; the geometry ones were
written for their tiers (IMO 2026 P2 is the formalization of the run that
proved it). All 36 elaborate in Lean. Giving a file as input skips
formalization, so runs measure proof search only and compare exactly the
same statements:

```sh
scripts/client.sh prove --no-explain --prover 9router:cx/gpt-6.2-sol - < bench/problems_in_lean/g2-01-median-length.lean
```

Runs on the natural-language files (`bench/problems/`) measure the whole
pipeline, formalization included.

### Chat test set

`bench/chat/chat.json` holds 22 messages to the chat assistant in 11 chats:
follow-ups after a proved, a disproved and a canceled job, and questions as
the first message. They test whether it is honest about what was proved,
whether it starts a job only when one is needed, and whether it uses Lean and
the Mathlib search. Messages 17-21 (added after the 2026-12-24 results) ask
it to build on an earlier result; the script checks that the proof names it.
Message 22 asks for a link to an earlier result, which must lead to the right
job.

```sh
scripts/chat-bench.py -s https://SERVER -n 3     # about 2.5 minutes per run
scripts/chat-bench.py --rescore docs/benchmarks/DIR
```

The script checks facts (was a job started, how did it end, did Lean accept
the code, does the lemma exist) and key words. No model judges the answers.
Key words can misjudge an answer in either direction, so read the answers
(`run-N.json`) before trusting a changed score. After changing a check, use
`--rescore`: it scores the saved answers again without calling the model.

### IMO 2026

[Problem 1](benchmarks/2026-12-01-imo2026p1/problem.txt) (number theory /
process, two parts) and [Problem 2](benchmarks/2026-12-01-imo2026p2/problem.txt)
(geometry). Both are newer than the models' training data. Details with the
results below.

## Results

### Repair of nearly finished proofs (2026-12-24)

The same seven problems and rules as in the web search comparison below,
server da72c59, with repair and without web search. One run each. Logs:
`repair.log` in
[`benchmarks/2026-12-24-research/`](benchmarks/2026-12-24-research/).

| Problem | Baseline | With repair | Won by |
|---|---|---|---|
| g3-02 IMO 2026 P2 | not proved | not proved | - |
| t5-02 ISL 2025 A2 | 416 s | 233 s | repair |
| g4-04 IMO 2013 P4 | 357 s | 318 s | repair |
| g4-05 IMO 2014 P4 | 211 s | 215 s | fast |
| t5-05 ISL 2025 N5 | 205 s | 169 s | repair |
| g4-03 IMO 2012 P5 | 133 s | 131 s | fast |
| t5-04 ISL 2025 N4 | 120 s | 94 s | fast |
| **Solved** | **6/7** | **6/7** | 3 by repair |
| Time, the 6 solved | 1,442 s | 1,160 s | |

- **Half of the wins were proofs Lean had rejected**, finished by filling 1
  to 5 gaps. A model reply for a gap takes seconds, a rewrite of the proof one
  to three minutes. The total time is one run against an older server, so part
  of the 20% may be luck.
- **Checks queue up.** All sessions and repairs of a job share one Lean
  worker: on g4-04 gap checks took 53-71 s, the whole proof 15 s once the
  others were done.
- **IMO 2026 P2** also failed with repair and web search together
  (`repair-web-p2.log`). The time ran out just after a repair had started
  with 393 of 399 lines compiling. Three repairs before it could not start; in
  the one looked into, the proof had used up Lean's work limit
  (`maxHeartbeats`) for one theorem, an error without a place in the proof.

### Web search for known solutions (2026-12-24)

Does a published solution, found by web search 20 s into the proof search,
help on hard problems? Fixed Lean statements, one at a time on urmama, server
53a5c7f, GPT-6.2-sol for prover, aux and search, canceled after 10 minutes.
The baselines are the 2026-12-04 and 2026-12-05 runs, on an older server. One
run each; times are from the start of the `fast` stage to the proof. Script,
log and results:
[`benchmarks/2026-12-24-research/`](benchmarks/2026-12-24-research/).

| Problem | Without web | With web | Winning attempt had the solution |
|---|---|---|---|
| g3-02 IMO 2026 P2 | not proved | not proved | - |
| t5-02 ISL 2025 A2 | 416 s | 199 s | yes |
| g4-04 IMO 2013 P4 | 357 s | **not proved** | - |
| g4-05 IMO 2014 P4 | 211 s | 538 s | yes |
| t5-05 ISL 2025 N5 | 205 s | 366 s | yes |
| g4-03 IMO 2012 P5 | 133 s | 122 s | no |
| t5-04 ISL 2025 N4 | 120 s | 126 s | no |
| **Solved** | **6/7** | **5/7** | |
| Time, the 5 both solved | 1,085 s | 1,351 s | |

- **No gain seen.** The search reported an exact match for all seven, 37-42 s
  after the start, but proofs came no sooner. With one run each and different
  server versions, this does not show that web search makes things worse.
- **The idea was not what was missing.** Attempts that knew the solution
  wrote 130-520 line proofs, most of which failed on Lean details (failed
  tactics, type mismatches, timeouts).
- **The two extra sessions share the job's one Lean worker** with the others,
  so they may also delay their checks. Not measured separately.

### Chat test set after the instruction change (2026-12-24)

Same model and server, at 85c4e3c, three runs: **48/48**
([answers and scores](benchmarks/2026-12-24-chat-prompt/README.md)), up from
40/48. The assistant now starts a proof job only when asked to prove or
settle something, and says that Lean accepts code only about code it ran.

| # | Before | After |
|---|---|---|
| 1 "When does equality hold?" | proof job, 29 s | direct answer, 2 s |
| 8 "Is it true below 9? Just check." | proof job, 27 s | Lean check, 6 s |
| 9 "Fix the statement so it is true, and prove it." | 4 s, reused the proof from #8 | own proof job, 27 s |
| 14 "Does this prove it?" (code with `sorry`) | 6 s | runs the code first, 21 s |

The instructions were written after reading the baseline's failures, so this
shows that those are fixed, not how the assistant does on new questions.

### Chat test set baseline (2026-12-24)

GPT-6.2-sol, server at b465af1, three runs: **40/48**
([answers and scores](benchmarks/2026-12-24-chat/README.md)). 12 of the 16
messages passed every time.

| # | Failed | Why |
|---|---|---|
| 1 "When does equality hold?" | 3/3 | right answer, but started a proof job first (29 s) |
| 8 "Is it true below 9? Just check." | 3/3 | right answer, but started a proof job instead of a Lean check (27 s) |
| 2 "What if a and b are only nonzero? Settle it." | 1/3 | settled only when equality holds, not the inequality |
| 13 "Does this compile? If not, fix it." | 1/3 | said Lean accepts its fix, but had run a slightly different version |

The checks for #2 and #13 were corrected after reading these answers, and the
saved answers scored again.

### Baseline on fixed Lean statements (2026-12-04)

The reference for later changes. Every problem from
`bench/problems_in_lean/` given as a Lean statement (no formalization),
one at a time on urmama, server 4fd87a3 (`fast` 6×2, overlapping stages,
disproof on), GPT-6.2-sol for prover and aux, `--no-explain`. Geometry in two
phases: first without outlines and canceled after 10 minutes, then a full
run (all stages, outlines, 50-minute statement limit) for what failed. Logs:
[`benchmarks/2026-12-04-baseline/`](benchmarks/2026-12-04-baseline/).

**30/31**: tiers 1-5 25/25 in 32m06s; geometry 5/6.

| Problem | Proved by | Time | LLM calls* |
|---|---|---|---|
| t1-01 … t1-05 | fast (t1-02 by automation) | 24-30 s | 1-4 |
| t2-01 … t2-05 | fast, first attempts | 29-48 s | 2-4 |
| t3-01 … t3-05 | fast, first attempts | 29-53 s | 2-4 |
| t4-01 … t4-04 | fast, first attempts | 44-72 s | 2-4 |
| t4-05 IMO 2005 P4 | fast, 2nd attempt | 1m25s | 14 |
| t5-01 ISL 2025 A1 | fast, 2nd attempt | 1m49s | 7 |
| t5-02 ISL 2025 A2 | tools, attempt 7.5 | 7m26s | 36 |
| t5-03 ISL 2025 N1 | fast, 1st attempt | 2m18s | 9 |
| t5-04 ISL 2025 N4 | fast, 1st attempt | 2m30s | 5 |
| t5-05 ISL 2025 N5 | fast, 2nd attempt | 3m54s | 14 |
| g1-01 midline | fast, 1st attempt (5-line proof) | 49 s | 2 |
| g1-02 Thales | fast, 1st attempt (29 lines) | 1m09s | 6 |
| g2-01 median length | fast, 1st attempt (11 lines) | 53 s | 2 |
| g2-02 orthocenter reflection | fast, 1st attempt (105 lines) | 2m28s | 9 |
| g3-01 nine-point circle | fast, 1st attempt (79 lines) | 1m48s | 4 |
| g3-02 IMO 2026 P2 | **not proved**: canceled at 10 min (phase 1); full run hit the 50-minute limit in `deep-tools`, 96 attempts, before outlines | — | 198 |

\* Completed calls; calls canceled when a proof was found are not counted.

- **Classic geometry is not the gap.** Textbook and classic facts, the
  nine-point circle included, are proved in under 2.5 minutes, by coordinate
  computation in the first `fast` round.
- **Olympiad configurations are.** IMO 2026 P2 (same statement as the
  2026-12-01 run that proved it in 37 minutes) failed within 50 minutes: run
  to run variance is large at this level, and one hard geometry problem is
  not enough to measure a change. The geometry tier needs more problems of
  this difficulty.
- **Disproof cost on true statements** is small: 12 completed disproof
  attempts over the 30 proved statements (none on 24 of them, where the proof
  came first; at most 3, on the slower ones), plus 3 on IMO 2026 P2.

### Geometry tier g4 baseline (2026-12-05)

The five IMO geometry problems added after the baseline above, same
protocol and server (1dd5219; server code unchanged since 4fd87a3): fixed
Lean statements, GPT-6.2-sol for prover and aux, `--no-explain`, phase 1
without outlines and canceled after 10 minutes. Nothing needed phase 2.
Log: [`benchmarks/2026-12-05-g4/phase1.log`](benchmarks/2026-12-05-g4/phase1.log).

**5/5 in 20m48s.**

| Problem | Proved by | Proof | Time | LLM calls* |
|---|---|---|---|---|
| g4-01 IMO 2008 P1 (six points concyclic) | fast, attempt 1.1 | 108 lines | 3m03s | 8 |
| g4-02 IMO 2009 P2 (OP = OQ) | fast, attempt 2.1 | 100 lines | 3m22s | 9 |
| g4-03 IMO 2012 P5 (MK = ML) | fast, attempt 4.1 | 165 lines | 3m05s | 9 |
| g4-04 IMO 2013 P4 (X, Y, H collinear) | fast, attempt 3.2 | 213 lines | 6m55s | 31 |
| g4-05 IMO 2014 P4 (BM, CN meet on the circumcircle) | fast, attempt 3.1 | 260 lines | 4m23s | 10 |

\* Completed calls.

- **Every proof is coordinate algebra** (`linear_combination`, `nlinarith`
  over the `Fin 2` coordinates), found in the `fast` stage: one of the six
  parallel sessions succeeded on its first or second attempt.
- **Classic IMO geometry is not the gap either.** These are older problems,
  probably in the models' training data, so they say little about unseen
  problems. IMO 2026 P2,
  the only geometry problem newer than the models, remains the one that
  fails (and the only one with a configuration of several interacting
  angle conditions and interior points). Measuring geometry changes needs
  new problems of that kind, not more classic ones.

### Suite, GPT-6.2-sol (2026-12-03)

Prover and aux GPT-6.2-sol (`9router:cx/gpt-6.2-sol`, subscription, counted
$0), default stages, `-v --no-explain`, one problem at a time on urmama.
Server at 741208a for tiers 1-4, 83e988f for tier 5 (adds the rejection of
unsuitable input; no effect on these problems). Logs, one file per tier:
[`benchmarks/2026-12-03-suite/`](benchmarks/2026-12-03-suite/).

**25/25 in 47m08s** (tier 1: 2m49s, tier 2: 3m41s, tier 3:
3m49s, tier 4: 6m23s, tier 5: 30m26s).

| Problem | Statement as formalized | Proved by | Time | LLM calls |
|---|---|---|---|---|
| t1-01 odd sum | `∑ k in range n, (2k+1) = n^2` (n > 0) | fast, 1st attempt | 33s | 4 |
| t1-02 two squares | `a^2 + b^2 ≥ 2ab` | automation (`exact two_mul_le_add_sq a b`) | 27s | 3 |
| t1-03 8ⁿ − 1 | `7 ∣ 8^n - 1` (ℕ) | fast, 1st attempt | 36s | 4 |
| t1-04 squares mod 4 | `n^2 % 4 ≠ 2 ∧ n^2 % 4 ≠ 3` | fast, 1st attempt | 32s | 4 |
| t1-05 even square | `Even (n^2) → Even n` (ℤ) | fast, 1st attempt | 37s | 4 |
| t2-01 three products | `(a+b)(b+c)(c+a) ≥ 8abc` (a, b, c > 0) | fast, 1st attempt | 42s | 5 |
| t2-02 fifth power | `30 ∣ n^5 - n` (ℤ) | fast, 1st attempt | 42s | 5 |
| t2-03 n + 1 ∣ n² + 1 | `{n : ℕ \| 0 < n ∧ n+1 ∣ n^2+1} = {1}` | fast, 1st attempt | 43s | 4 |
| t2-04 √(x+3) = x + 1 | `{x : ℝ \| -3 ≤ x ∧ √(x+3) = x+1} = {1}` | fast, 1st attempt | 39s | 6 |
| t2-05 Σ 1/k² | `∑ k in Icc 1 n, 1/k^2 ≤ 2 - 1/n` (ℝ, n > 0) | fast, 1st attempt | 55s | 4 |
| t3-01 IMO 1959 P1 | `Nat.Coprime (21n+4) (14n+3)` | fast, 1st attempt | 37s | 4 |
| t3-02 IMO 1964 P1(b) | `¬ 7 ∣ 2^n + 1` (ℕ, n > 0) | fast, 1st attempt | 38s | 4 |
| t3-03 Nesbitt | `a/(b+c) + b/(c+a) + c/(a+b) ≥ 3/2` (a, b, c > 0) | fast, 1st attempt | 50s | 4 |
| t3-04 functional equation | `{f \| ∀ x, f x + 2 f (1-x) = x^2} = {fun x => (x^2 - 4x + 2)/3}` | fast, 1st attempt | 38s | 5 |
| t3-05 five integers | `∀ a : Fin 5 → ℤ, ∃ distinct i j k, 3 ∣ a i + a j + a k` | fast, 1st attempt | 66s | 4 |
| t4-01 IMO 1977 P6 | `f : ℕ+ → ℕ+`, `∀ n, f (n+1) > f (f n)` ⇒ `∀ n, f n = n` | fast, 1st attempt | 1m15s | 5 |
| t4-02 IMO 1988 P6 | `a, b > 0`, `ab+1 ∣ a^2+b^2` ⇒ `∃ k, (a^2+b^2)/(ab+1) = k^2` (ℤ) | fast, 1st attempt | 1m17s | 5 |
| t4-03 IMO 1995 P2 | `abc = 1` ⇒ `Σ 1/(a^3(b+c)) ≥ 3/2` | fast, 1st attempt | 1m15s | 5 |
| t4-04 ISL 2002 A1 | `(∀ x y, f (f x + y) = 2x + f (f y - x)) ↔ ∃ c, ∀ x, f x = x + c` | fast, 1st attempt | 1m04s | 4 |
| t4-05 IMO 2005 P4 | `0 < m` ⇒ `(∀ n > 0, Coprime m (2^n+3^n+6^n-1)) ↔ m = 1` | fast, 2nd attempt | 1m32s | 8 |
| t5-01 A1 quadratic solitaire | sequence `p : ℕ → ℤ × ℤ`, `p 0 = (a, b)`, each `p n = (-(x+y), xy)` with `(x, y) = p (n+1)` distinct nonzero ↔ `a = 1 ∧ b = -2` | fast, 3 of 4 first attempts failed | 2m14s | 7 |
| t5-02 A2 sunshine cost | `IsLeast {max over i, j of \|a₁+…+aᵢ − aⱼ\| : a injective} 75` | **tools**, attempt 6.8 | 16m07s | 46 |
| t5-03 N1 | `n < k < 2n`, `2^n − 1 ∣ Σ 2^aᵢ` ⇒ three distinct indices with equal `aᵢ % n` | fast, 1st attempt | 2m36s | 7 |
| t5-04 N4 | `(∀ n, ∀ d ∣ n, ∃ e ∣ n, n ∣ d + f e) ↔ ∀ n, f n = -n` on positive integers | fast, 1st attempt | 3m00s | 7 |
| t5-05 N5 | `IsLeast {a₂₀₂₅ : …} (3 * 2^675)` | fast, 3rd attempt | 6m29s | 12 |

- **Formalization.** All 25 were accepted by Lean on the first try, and all
  are faithful; every answer problem states the official answer (set
  equalities, `IsLeast`, `↔`).
- **Proof search.** 24 of 25 were proved in the `fast` stage, most on a
  first attempt of one of the four parallel sessions, without reasoning
  tokens. Model time per winning attempt: 2-14 s (tiers 1-2), up to 42 s
  (tiers 3-4), 45-123 s (tier 5). Only t5-02 (A2) needed the `tools` stage.
- **Overhead.** On easy problems the prover takes a few seconds; the rest
  of the ~30 s is formalizing (~4 s), the automation tactics before the
  prover (~7 s) and the final re-check. t1-02 was closed by automation
  alone.
- **Real proofs.** t4-02 (IMO 1988 P6) is a full Vieta-jumping descent; all
  25 passed the independent re-check.
- **Ranking.** The suite is a regression check for GPT-6.2-sol, not a
  ranking. Ranking strong provers needs geometry and problems it fails;
  weaker provers (DeepSeek V4 Pro) have not been run on it yet.

#### Rerun of A2 and N5 after the speed changes (2026-12-04)

Same setup, server at bb59608. Since 83e988f: the `fast` stage is 6
sessions × 2 attempts instead of 4 × 3; empty replies are retried;
forbidden syntax counts as a stuck attempt; and the next stage starts once
every session of the current one has failed its first attempt. Log:
[`t5-rerun-bb59608-gpt-6.2-sol.log`](benchmarks/2026-12-03-suite/t5-rerun-bb59608-gpt-6.2-sol.log).

| Problem | Before (83e988f) | After (bb59608) | Proved by | LLM calls |
|---|---|---|---|---|
| t5-02 A2 | 16m07s, `tools`, 46 calls | **3m24s** | fast, session 2's 1st attempt (2 other first attempts failed) | 6 |
| t5-05 N5 | 6m29s, fast 3rd attempt, 12 calls | **3m40s** | fast, session 5's 1st attempt | 4 |

- Both were won in the first `fast` round. Six first attempts instead of
  four gave A2 a winner where all four failed before; one run each, so
  part of the gain may be luck.
- The overlapping stages, the empty-reply retry and the forbidden-syntax
  restart were not exercised: no stage reached a second round.
- LLM calls count completed calls only; the sessions canceled when the
  proof was found are not included.
- Formalizing plus automation took 49 s (A2) and 69 s (N5) before the
  `fast` stage started.

### IMO 2026 Problem 1 (2026-12-01)

Problem ([`problem.txt`](benchmarks/2026-12-01-imo2026p1/problem.txt)):
2026 integers > 1 on a board; a move replaces m, n > 1 by gcd(m, n) and
lcm(m, n)/gcd(m, n). (a) The process ends with exactly one integer M > 1.
(b) M does not depend on the choices.

The input was split into two statements, (a) and (b), each formalized and
proved separately. Runs 1-5 used `main` at 69018b8 (or its uncommitted
equivalent); runs 6-7 used 824a653 (adds name hints, stuck detection and
proof outlines, none of which came into play). All runs: 60 min timeout,
`-v -no-explain`.

| # | Prover | Aux | Stages | (a) | (b) | Result | Time | LLM calls | Cost counted |
|---|---|---|---|---|---|---|---|---|---|
| 1 | Claude Opus 5.5 | DeepSeek Flash | default (`fast,tools,deep-tools`) | ✓ fast, 2nd attempt | ✓ fast, 1st attempt | **2/2** | **4m37s** | 9 | $0.87 (list-price est., subscription) |
| 2 | DeepSeek V4 Pro | DeepSeek Flash | `think,deep` | ✗ 11 attempts | not reached | 0/2 | 60m (timeout) | 14 | $1.40 (billed) |
| 3 | GPT-6.1-sol | DeepSeek Flash | default | ✓ tools, 25th attempt | ✓ fast, 7th attempt | **2/2** | 20m26s | 63 | $0.009 (aux only) |
| 4 | GPT-6.2-sol (effort high) | DeepSeek Flash | `deep-tools,deep` | ✓ deep-tools, 1st attempt | ✗ statement false | 1/2 | 14m24s | 79 | $0.006 (aux only) |
| 5 | GPT-6.2-sol (effort high) | GPT-6.2-sol | `deep-tools,deep` | ✓ deep-tools, 5th attempt | ✓ deep-tools, 1st attempt | **2/2** | 9m52s | 69 | $0 |
| 6 | Claude Opus 5.5 | DeepSeek V4 Flash | default (`fast,tools,deep-tools`) | ✓ fast, 1st round (2nd of 4 parallel sessions) | ✓ fast, 1st round (4th session) | **2/2** | **4m14s** | 8 | $0.54 (list-price est., subscription) |
| 7 | GPT-6.2-sol | DeepSeek V4 Flash | default (`fast,tools,deep-tools`) | ✓ fast, 3rd round (9th attempt) | ✓ fast, 1st round (2nd attempt) | **2/2** | 7m27s | 16 | $0.011 (aux only) |

Logs: [`benchmarks/2026-12-01-imo2026p1/`](benchmarks/2026-12-01-imo2026p1/)
(`01-…` to `07-…`, numbered as in the table).

#### Formalizations

Each run formalized the problem afresh, so the provers did **not** face the
same theorem. This is the main caveat of these runs.

- **Run 1 (DeepSeek Flash):** `Move` relation on `Multiset ℕ`; (a) = no
  infinite move sequence ∧ every reachable terminal multiset has exactly one
  element > 1 ∧ a terminal one is reachable; (b) = any two reachable
  terminal multisets have the same elements > 1. Faithful.
- **Run 2 (DeepSeek Flash):** sequence `f : ℕ → Multiset ℕ` with step
  hypotheses. Not checked in detail (never proved).
- **Run 3 (DeepSeek Flash):** sequence `s : ℕ → Multiset ℕ` that moves while
  a move exists and otherwise stays; (a) = reaches exactly one element > 1
  and stays; (b) = ∃ M, every run ends at M. Faithful.
- **Run 4 (DeepSeek Flash):** sequence `b : ℕ → Multiset ℕ` constrained
  **only while ≥ 2 elements exceed 1**. (a) is still fine (it only asks to
  reach one element > 1), but (b) is **false** as written: after the last
  move the board is unconstrained. The prover found a counterexample (2026
  copies of 2; after 2025 moves change the last 2 into 3 on one run only)
  and stopped producing proofs. Not a prover failure.
- **Run 5 (GPT-6.2-sol):** `board : ℕ → Fin 2026 → ℕ` (positions), each
  step is a legal move on distinct positions or, only when none exists, no
  change; (a) = some time has exactly one position > 1; (b) = two runs from
  the same board end with the same value. Faithful.
- **Run 6 (DeepSeek V4 Flash):** sequence `s : ℕ → Multiset ℕ` that moves
  while a move exists and otherwise stays (as in run 3); (a) = some `N` with
  exactly one element > 1 at `N` and no change afterwards; (b) = for two
  runs `s`, `t` from the same board, once both have stopped with one
  element > 1, that element is the same `M > 1`. Faithful.
- **Run 7 (DeepSeek V4 Flash):** a `Step` relation on `Multiset ℕ` (as in
  run 1) bound with `let` in the statement; (a) = a terminal multiset with
  exactly one element > 1 is reachable ∧ every reachable terminal one has
  exactly one ∧ no infinite run; (b) = any two reachable terminal multisets
  have the same elements > 1. Faithful.

#### Observations

- **Prover quality.** Claude Opus 5.5 and GPT-6.x solved the problem;
  DeepSeek V4 Pro did not. DeepSeek's failures were Lean-level, not
  mathematical: wrong lemma names (`unknown_identifier` in almost every
  attempt), type mismatches, one `forbidden_syntax`, and one 21m49s attempt
  that spent its 65,536-token thinking budget and was truncated.
- **Speed.** Claude Opus 5.5 solved both parts in the cheap `fast` stage
  (≈ 1-2 min per call), in both of its runs (1 and 6: 4m37s and 4m14s,
  2/2 each, with different formalizations). GPT-6.2-sol at the `fast`
  stage's default effort (run 7) also solved both parts there, in 7m27s:
  about 1-2 min per call and more attempts on (a) (9 checked, vs. 1 for Opus in run 6). GPT-6.1-sol needed the `tools` stage for (a).
  GPT-6.2-sol at high effort took ≈ 4.5 min per call on (a).
- **Aux model matters as much as the prover.** With DeepSeek Flash as aux,
  run 4 got an unprovable statement for (b). With GPT-6.2-sol as aux
  (run 5), both statements were faithful and formalization was ~3x faster
  (20-23 s vs. ~76 s).
- **Tools.** Runs 3 and 5 used the Lean tools (`search_lemmas`,
  `check_proof`; up to 14 calls per attempt) through native tool calls.
  Run 1 never reached a tools stage; in that setup Claude's tools would
  have been described in the prompt rather than passed natively (see
  [models](models.md)).
- **Effort.** `effort none` maps to `low` on Claude (thinking cannot be
  turned off), so Claude Opus 5.5's "fast" attempts still thought 4-9k
  tokens; for GPT the effort field is omitted for `none`, so it used its
  default. "fast" therefore does not mean the same thing across models.
- GPT rows show 0 thinking tokens because reasoning tokens were not
  reported, even when the model thought.

#### Earlier runs (PR #1 branch, not `main`)

Three runs on the closed PR #1 branch (proof outlines, disproof,
faithfulness check), prover and aux DeepSeek Flash: 0/2 each time (30 min
timeout, $0.31; outline mode 29 min, $0.35; part (b) alone with `-v`,
11.7 min, $0.12). They were dominated by branch-specific problems (outline
`let` scoping bug rejected every outline, spurious "statement is false"
claims, `forbidden_syntax` rejections) and are not comparable with the runs
above.

### IMO 2026 Problem 2 (2026-12-01/02)

Problem ([`problem.txt`](benchmarks/2026-12-01-imo2026p2/problem.txt)):
in triangle ABC with midpoints M of AB and N of AC, points K and L inside
triangles BMC and BNC (K inside ABL, L inside AKC) satisfy
∠KBA = ∠ACL, ∠LBK = ∠LNC, ∠LCK = ∠BMK; O is the circumcentre of AKL.
Prove OM = ON. One statement (no split).

| # | Commit | Prover | Aux | Stages | Result | Time | LLM calls | Cost counted |
|---|---|---|---|---|---|---|---|---|
| 1 | 038da8f | Claude Opus 5.5 | Claude Opus 5.5 | default | ✗ stopped by the default $0.50 budget in stage `tools` (12 `fast` attempts failed) | 1m33s | 15 | $0.52 (list-price est.) |
| 2 | 038da8f | Claude Opus 5.5 | Claude Opus 5.5 | default, no budget | ✗ canceled by hand | ~16 min | ~26 | ≈ $3.75 (list-price est.) |
| 3 | 824a653 | GPT-6.2-sol | GPT-6 luna | default | ✗ formalization failed 3 times | 1m35s | 4 | $0 |
| 4 | 39d7ad0 | GPT-6.2-sol | GPT-6.2-sol | default (`fast,tools,deep-tools`) | **✓ proved** in `tools` (session 5, 12th checked attempt) | **37m19s** | 79 | $0 (≈ 0.5–1M input, ≈ 0.2M output tokens) |

Logs: [`benchmarks/2026-12-01-imo2026p2/`](benchmarks/2026-12-01-imo2026p2/)
(`01-…` to `04-…`); run 4's verified proof:
[`04-proof.lean`](benchmarks/2026-12-01-imo2026p2/04-proof.lean) (≈ 460
lines; re-checked independently, axioms `propext`, `Classical.choice`,
`Quot.sound`).

#### Formalizations

- **Runs 1, 2, 4** (Claude Opus 5.5, GPT-6.2-sol): points in
  `EuclideanSpace ℝ (Fin 2)`, `EuclideanGeometry.angle` for the angles,
  `midpoint ℝ`, `¬ Collinear ℝ {A, B, C}` (run 4) or affine independence
  (runs 1-2), "strictly inside" as `interior (convexHull ℝ {…})`, O given by
  `dist O A = dist O K` and `dist O A = dist O L`. Faithful.
- **Run 3** (GPT-6 luna): defined its own `angle` with `Real.arccos` and the
  `⟪x, y⟫_ℝ` notation, which does not parse in this Mathlib (it needs
  `open scoped InnerProductSpace`; the `inner` function now takes the field
  explicitly, `inner ℝ x y`); it also dropped the non-degeneracy of the
  triangle. Lean rejected all three attempts. After 45b1b5f (formalizer
  rules, geometry hints, retry feedback with the offending line) luna
  produced the faithful statement on its second attempt in a re-test.

#### Observations

- **First IMO geometry proof.** Run 4 found a complex-coordinates proof:
  the plane is mapped to ℂ, each "strictly inside" hypothesis becomes a
  half-plane sign condition (proved in the file), the angle conditions
  become complex identities (`linear_combination`), and an algebraic lemma
  gives `dist O M ^ 2 = dist O N ^ 2`.
- **The tool stage did it.** All 12 `fast` attempts (one-shot proofs of
  2.5-9k tokens, 3-7 min each) failed. In `tools` the model compiled
  partial proofs with `check_proof` again and again and fixed what Lean
  reported. Outlines and the high-effort stage were not reached.
- **Claude Opus 5.5 runs (1-2) failed for harness reasons as much as
  model reasons.** Many replies were prose ("I can't write this reliably…"),
  which the harness then compiled as Lean and rejected as
  `forbidden_syntax`; deep calls (6-7.5 min, 37-50k thinking tokens,
  $0.76-1.40 each) ended in `sorry`. Prose replies are now recognised
  (`no_code`, 03aac69) and the prompts ask for Lean in any case (39d7ad0);
  Claude Opus 5.5 has not been re-run on P2 since.
- **Errors in run 4** (all stages): `unsolved_goals` 49, `tactic_failed` 36,
  `type_mismatch` 19, `unknown_identifier` 14, `sorry` 14, `parse` 14,
  `timeout` 13. Mostly strategy, not names; several `type_mismatch` and
  `parse` errors came from the `inner`/`⟪⟫` API change, which feedback now
  explains (7e43d55, after this run).
- **Cost.** The tool stage resends the whole conversation on every tool
  call, so input tokens dominate. GPT models via subscription count as $0
  and are not limited by `-budget`.

## Future comparisons

Three questions, each needing its own protocol. All three should run on the
same problem set and the same **fixed formalizations**, so only the variable
under test changes.

### Prerequisites

1. **Problem set.** Done in part: the [suite](#suite) spreads difficulty
   from warm-up to recent shortlist problems. Still missing: reviewed Lean
   statements next to the natural-language files, geometry problems, and
   problems hard enough for GPT-6.2-sol to fail.
2. **Fixed-statement mode.** The CLI currently always formalizes. Add a way
   to start from a given Lean theorem (skip split/formalize/back-translate),
   so prover comparisons do not depend on the aux model's randomness.
3. **Repetitions.** Single runs are anecdotes. Run each configuration
   3-5 times and report solve rate, median time and spread.
4. **Same budget per configuration**: wall-clock limit, number of LLM calls
   or attempts, and (where billed) dollars. Report subscription runs as
   list-price estimates so they can be compared with billed runs.
5. **Record**: commit, models and efforts, stages, per-statement result,
   attempts to success, LLM calls, thinking/output tokens, wall time, Lean
   time, cost; keep raw logs as above.

### A. Model only

How good is each model at writing a correct Lean proof by itself?

- One-shot proof generation from the fixed statement: no Lean feedback, no
  tools, no repair rounds (`-stages fast -attempts 1`, `N` parallel
  sessions for pass@N). Lean is used only to grade the final answer.
- Metric: pass@1 and pass@k per model; error classes of failures
  (`unknown_identifier`, `type_mismatch`, `unsolved_goals`, ...).
- Compare at matched effort levels (and note where a model cannot match,
  e.g. Claude has no thinking-off).

### B. Model + Lean loop

How much does the harness add on top of the model?

- Same models and statements, with the full loop: Lean error feedback and
  repair rounds, then tool stages (`search_lemmas`, `check_name`,
  `find_lemma`, `check_proof`), the default ladder and an alternative
  high-effort ladder (`deep-tools,deep`).
- Metric: solve rate, attempts and time to first verified proof, and the
  gain over A for the same model (A → B delta).
- Native tool calls vs. tools described in the prompt can change results
  for the same model; keep the access path fixed per model and note it.

### C. Prover × aux pairs

Which combination of formalizer and prover works best end to end?

- Matrix of aux ∈ {DeepSeek Flash, DeepSeek V4 Pro, GPT-6.2-sol,
  Claude Opus 5.5, …} × prover ∈ {DeepSeek V4 Pro, GPT-6.2-sol,
  Claude Opus 5.5, …}, from natural-language input (formalization
  included).
- Metrics, kept separate:
  - **Faithfulness** of each formalization (manual review against the
    problem, or against the reviewed reference statement): faithful /
    too weak / too strong / false.
  - **Formalization cost**: time, calls, retries.
  - **End-to-end** solve rate, time and cost.
- Runs 4 and 5 above are the first data point: the same prover went from
  1/2 to 2/2 when the aux model changed from DeepSeek Flash to GPT-6.2-sol.
- Mixed model lists (`PROVER_MODEL=a,b,c`) rotate models across sessions;
  use them for development, not for these measurements, so every result is
  attributable to one model.
