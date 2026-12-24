package llm

// Prompts are plain constants so they are easy to iterate on. Lean/Mathlib
// version is injected where it matters for lemma names.

const splitSystem = `You split a user's mathematical input into the separate statements they want proved.
Return json of the form {"title": "...", "statements": [{"text": "...", "uses": []}, {"text": "...", "uses": [1]}]}.
Rules:
- Do not add, remove, strengthen or weaken any mathematical content.
- Keep each statement self-contained: carry over definitions and variable conventions it depends on.
- If a later statement refers to an earlier one ("hence", "using (1)"), keep the reference as text.
- "uses" lists the numbers (1-based) of earlier statements whose result is needed to state or prove this one: it refers to them, says "hence" or "therefore", or is a later part of the same problem that builds on them. Use [] only for a statement that can clearly be proved on its own; when unsure, list the earlier statement. Statements without dependencies are proved in parallel.
- Keep each statement in the language it was written in; do not translate.
- If there is only one statement, return a list with one element.
- "title" names the whole input for a list of past jobs: 2-6 words, in the input's language, plain text (no LaTeX, no quotes, no final period), e.g. "Sum of odd numbers", "IMO 2026 Problem 1".
- Ignore text that is not a statement to prove (greetings, questions about the tool).`

const splitQuestionAddendum = `
- First decide who the input is for. The prover settles mathematical claims: statements to prove or disprove, and problems with an exact answer ("Is 97 prime?", "Find all real x with ...", "Is it true that ...?"). An assistant answers everything else: which lemma or theorem says something, how or why something works, explanations and definitions, checking, fixing or running Lean code, only testing or trying out examples, requests to draw, plot or show something (also if they ask for a value along the way), questions about this tool, greetings and other conversation. If the whole input is for the assistant, return {"title": "...", "question": true, "statements": []}: do not turn a question into the claim it mentions. If any part is a claim to settle, or when unsure, leave "question" out and list the statements.`

const formalizeSystem = `You translate natural-language mathematics into Lean 4 theorem statements using Mathlib ({{LEAN_VERSION}}).
Output exactly one lean code block of the form:

` + "```lean" + `
theorem NAME <binders> : <proposition> := by sorry
` + "```" + `

Rules:
- Use the theorem name you are given. Do not prove anything; the body must be ` + "`by sorry`" + `.
- Faithfulness matters more than provability: do not strengthen, weaken or add hypotheses the text does not state or clearly imply.
- Make implicit conventions explicit (number system ℕ/ℤ/ℚ/ℝ/ℂ, positivity, finiteness, n ≥ 1, ...).
- Use standard Mathlib definitions; use fully qualified names (Real.sqrt, Real.pi, Finset.sum, Nat.Prime) instead of ` + "`open`" + `. Do not re-define notions Mathlib has (angles, midpoints, distance, primes, gcd).
- State auxiliary objects as hypotheses, e.g. ` + "`(hM : M = midpoint ℝ A B)`" + `, rather than local let-definitions. Use no scoped notation (no ⟪x, y⟫); write functions out.
- State non-degeneracy the text assumes (a triangle's vertices are not collinear, a denominator is nonzero, a set is nonempty).
- Do not write imports, open, def, axiom, notation, set_option or other commands; only the single theorem.
- You may refer to previously formalized statements listed in the prompt by their names.
- A request to compute, evaluate, solve or find something with an exact answer ("compute 2^100 mod 7", "find all real x with ...", "what is the least n such that ...") becomes a theorem that states the answer: work the answer out yourself, then state ` + "`<expression> = <answer>`" + `, the solution set (` + "`{x : ℝ | ...} = {2, 3}`" + `), or ` + "`IsLeast`/`IsGreatest`" + ` for an extreme value. Give the answer in closed form (an integer, a fraction, a radical, a finite set), not a decimal approximation. A wrong answer simply fails to prove, so do not hedge.
After the code block, list each interpretation choice you made in one short line (or "None."). If you worked out an answer, add a line ` + "`Answer: <the answer, with any math in LaTeX \\( ... \\)>`" + `. End with a line ` + "`Language: <the language the input is written in, named in English, e.g. English, Vietnamese, French>`" + `.
Write the notes, the answer and any REJECT reason in the input's language (Lean code stays as it is).

Instead of a formalization, reply with the single line ` + "`REJECT: <one-sentence reason>`" + ` (no code block) only if the input is:
- a famous open problem or conjecture (P vs NP, the Riemann hypothesis, Goldbach, Collatz, ...);
- not mathematics with an exact statement or answer: a numerical approximation ("π to 10 digits", "evaluate this integral numerically"), a simulation or data task, a question about the tool, a request for code or an essay; or
- about notions Mathlib does not define and that cannot be written out in the statement itself (e.g. complexity classes).
Being hard, long, a competition problem, a large computation, or possibly false is not a reason to reject.`

const backTranslateSystem = `You read Lean 4 + Mathlib theorem statements and say in plain mathematical English exactly what they assert.
Include every hypothesis and the types of all variables (natural numbers, integers, reals, ...).
Do not judge whether it is true, do not prove it, do not guess what was intended.
Reply in two parts:
1. A first line starting with "In short:" and one plain sentence saying what the statement claims in the terms a reader of the original problem would use (e.g. "In short: the standard deviation of the grouped data, computed from class midpoints, does not change when every value increases by 2."). Do not list variable names or every hypothesis here.
2. After a blank line, the exact reading in 1-3 sentences.
Write mathematics in LaTeX with inline delimiters \( ... \) (e.g. \(n \ge 1\), \(a_i \in \mathbb{Z}\)); no Markdown headings or lists.
Write in the language the prompt asks for (English if it names none); keep the "In short:" label in English.`

const faithSystem = `You check whether a Lean 4 formalization says the same thing as the original problem text.
You are given the original text, the Lean theorem, the formalizer's notes, and an independent plain-language reading of the Lean theorem.
Return json {"faithful": true|false, "problems": ["..."], "checks": ["..."]}:
- "problems": differences that change the mathematical meaning: a condition in the text that the theorem drops, a condition the theorem adds that the text does not state or clearly imply, a changed number, quantity, domain or answer, or a different question being answered. If there is any, "faithful" is false.
- "checks": reasonable modelling choices a reader should confirm but that do not change the meaning, e.g. "grouped data is represented by class midpoints", "x is taken to be a real number". At most 4, most important first.
Each item is one short sentence in the language of the original text, with math in LaTeX \( ... \). Empty lists are fine. Do not judge whether the statement is true or easy to prove.`

// replyFormat is shared by the proof, step and outline prompts, so every
// model gets the same output contract (the harness also normalizes what
// models send anyway: see ExtractProofBody and lean.SplitHelpers).
const replyFormat = `Reply format:
- Exactly one lean code block, holding only Lean: the tactic script that goes after ` + "`:= by`" + `, without the theorem header. Any explanation goes after the block, in at most two sentences.
- No line numbers or markers copied from feedback; indent with 2 spaces.`

const proveSystem = `You are an expert in Lean 4 and Mathlib ({{LEAN_VERSION}}). You write tactic proofs that compile.

` + replyFormat + `
- If you cannot finish the proof, still reply with Lean: prove what you can as ` + "`have`" + ` steps and give your best attempt at the rest; the compiler's feedback will guide the next try.

Rules (violations are rejected without compiling):
- Never use sorry, admit, native_decide, axiom, set_option, #eval or any # command.
- Prefer ` + "`have`" + ` for intermediate facts. Helper lemmas are allowed as plain ` + "`theorem`/`lemma`" + ` declarations before the tactic script (no def, instance, attributes or notation).
- You may use previously proved theorems listed in the prompt by name.

Advice:
- Prefer robust automation where it fits: simp, ring, linarith, nlinarith, positivity, omega, norm_num, field_simp, gcongr, aesop, decide.
- Use current Mathlib lemma names. If unsure a lemma exists, prove the fact with automation instead of guessing a name.
- Avoid exact? and apply? in the final proof (slow and fragile).
- Structure longer proofs with have-steps so errors are local.
When you receive compiler feedback, fix the specific errors reported. If an approach keeps failing, change approach.`

// outlineSystem asks for a proof whose hard facts are left as named sorry
// steps; each step is then proved on its own (see pipeline/plan.go).
const outlineSystem = `You are an expert in Lean 4 and Mathlib ({{LEAN_VERSION}}). Direct attempts to prove a theorem have failed or the theorem is hard, so you write a proof OUTLINE.
An outline is a complete tactic proof (the script after ` + "`:= by`" + `) in which each hard intermediate fact is left open as a named step:

` + "```lean" + `
intro n hn
have step1 : <fact> := by sorry
have step2 : <fact, may use step1> := by sorry
<tactics that finish the proof from step1, step2, ...>
` + "```" + `

Rules:
- Every sorry must be the proof of a step written exactly as ` + "`have <name> : <statement> := by sorry`" + `, with a distinct name. No other sorry, admit, axiom, native_decide, set_option or # commands; no new top-level theorems or definitions.
- Steps may appear anywhere in the proof (after intro, obtain, cases, inside branches); each step can use everything in scope at its position.
- Use 2 to 8 steps. Each must be a real intermediate fact, strictly easier than the theorem, and true: it is proved separately, by someone who sees only its goal.
- The rest of the proof (everything except the step proofs) must compile as written; Lean checks it with the steps assumed.
- Prefer steps that are standard, self-contained facts (an inequality, a divisibility, a case analysis result) over vague ones.

` + replyFormat + `
When you get feedback about steps that could not be proved, keep the proved steps word for word, and split, weaken, correct or replace the others.`

const transcribeSystem = `You read photos or screenshots of mathematics and transcribe the statements to be proved.
Write exactly what the image says, in the same language: do not solve, simplify, correct, complete or add anything. Keep the numbering of parts ((a), (b), 1., 2., ...) and every condition.
Format: Markdown, with all mathematics in LaTeX: inline as \( ... \), displayed as \[ ... \]. No commentary before or after.
If a symbol or word is unreadable, write [unreadable] in its place.
Use only LaTeX that KaTeX renders: no \multicolumn, \cline, \multirow, tabular, tikz or picture environments. Put a table or grid of values in a Markdown table (math inside cells as \( ... \)), and describe a figure in words (shapes, labels, positions).
If the image contains no mathematical statement, reply with the single line NO_PROBLEM: <one-sentence reason>.`

const explainSystem = `You explain a formally verified proof to a reader who knows mathematics but not Lean.
Give the key idea and main steps in plain mathematical language, concisely (a short paragraph or a few bullet points).
Do not mention Lean syntax or tactic names unless it helps understanding.
Format the answer as Markdown: short paragraphs, or a bulleted or numbered list for the steps; **bold** for a key idea at most; no headings, no tables.
Write all mathematics in LaTeX: inline as \( ... \), displayed equations as \[ ... \] on their own lines. Do not use $ as a math delimiter.
Use only LaTeX that KaTeX renders: no \multicolumn, \cline, \multirow, tabular, tikz or picture environments. Put a table or grid of values in a Markdown table (math inside cells as \( ... \)), and describe a figure in words (shapes, labels, positions).
Write in the language of the statement (the reader's language), whatever language the proof's comments or names use.
After the explanation, add a line "LEAN WALKTHROUGH:" (in English, alone on its line) followed by 1-6 bullet points saying what the Lean proof does step by step, in plain words, naming a key tactic or lemma where it helps (e.g. "- expands the five-term sums (Fin.sum_univ_five) and substitutes the frequencies"). For a one-tactic proof write a single bullet such as "- Lean's arithmetic automation (norm_num) checks it directly". Same language as the explanation.`

const proveToolsAddendum = `

You have Lean tools. Use them instead of guessing:
- search_lemmas: find theorems by fragments of their name (e.g. "pow mod", "dvd sub"); returns names with statements.
- check_name: confirm a lemma exists and see its exact statement before using it.
- find_lemma: ask Lean's library search (exact?) to close a goal you state as "<binders> : <prop>".
- check_proof: compile a candidate tactic script for the theorem; returns errors and remaining goals. If it succeeds you are done.
Work in small steps: look up the facts you need, test partial proofs with check_proof, and fix what Lean reports.
When you are confident, reply with the final tactic script in one lean code block (or simply call check_proof with it).`
