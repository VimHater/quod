// Command prove runs the full pipeline on natural-language input from the
// command line, printing progress to stderr and the result to stdout.
//
//	go run ./cmd/prove "For all real x, x^2 - 2x + 1 >= 0."
//	echo "..." | go run ./cmd/prove -confirm=false
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"mathprover/internal/dotenv"
	"mathprover/internal/lean"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

func main() {
	var (
		leanDir    = flag.String("lean-dir", "lean_env", "Lake project with Mathlib (see scripts/bootstrap.sh)")
		envFile    = flag.String("env", ".env", "dotenv file with provider keys and PROVER_MODEL / AUX_MODEL")
		workers    = flag.Int("workers", 1, "warm Lean workers; each job gets a fresh one (use 2 in -i mode to skip the ~4s restart between jobs)")
		sandbox    = flag.String("sandbox", "bwrap", "Lean process isolation: bwrap | none")
		sbMem      = flag.String("sandbox-mem", "10G", "memory limit per Lean worker; empty = none")
		sbTasks    = flag.Int("sandbox-tasks", 256, "process/thread limit per Lean worker; 0 = none")
		model      = flag.String("model", "", "prover model, PROVIDER:MODEL with PROVIDER one of deepseek, 9router, openai, anthropic, claude-cli (bare deepseek-* ids work too; default: PROVER_MODEL, else deepseek-flash)")
		auxModel   = flag.String("aux-model", "", "model for splitting, formalizing, back-translation and explanations (default: AUX_MODEL, else deepseek-flash, or the prover model when DeepSeek is not configured)")
		claudeBin  = flag.String("claude-bin", "claude", "Claude Code CLI for claude-cli: models")
		claudeFree = flag.Bool("claude-free", false, "count claude-cli calls as $0 instead of their list-price estimate (the subscription is not billed per call, but budgets then no longer limit usage)")
		effort     = flag.String("effort", "", "single stage at this effort (none|low|high|max) instead of the ladder")
		stagesArg  = flag.String("stages", strings.Join(pipeline.DefaultStageNames, ","), "proof-search ladder: comma-separated presets (fast, tools, tools-low, think, deep, deep-tools)")
		attempts   = flag.Int("attempts", 0, "if > 0: proof attempts per session in every stage")
		parallel   = flag.Int("parallel", 0, "if > 0: parallel proof sessions in every stage")
		parStmts   = flag.Int("parallel-statements", 0, "independent statements proved at once (default 3; 1 = in order, each seeing every earlier one)")
		sequential = flag.Bool("sequential-stages", false, "start each stage only after the previous one ended (default: once all its sessions failed a first attempt)")
		noAuto     = flag.Bool("no-auto", false, "skip trying automation tactics before the LLM")
		noDisprove = flag.Bool("no-disprove", false, "do not also look for a disproof (a proof of the negation) alongside the first stage")
		noHints    = flag.Bool("no-name-hints", false, "do not suggest similar declaration names for unknown identifiers")
		budget     = flag.Float64("budget", 0.50, "max USD to spend (0 = unlimited)")
		timeout    = flag.Duration("timeout", 30*time.Minute, "overall time limit")
		formTries  = flag.Int("formalize-attempts", 0, "Lean-rejected formalizations before giving up (default 3; from the 3rd on, the prover model formalizes)")
		noPlan     = flag.Bool("no-plan", false, "no proof-outline stage after the ladder fails")
		planFirst  = flag.Bool("plan-first", false, "start with proof outlines (the ladder still runs if they fail)")
		planTries  = flag.Int("plan-attempts", 0, "outlines per statement (default 3)")
		stepTries  = flag.Int("step-attempts", 0, "proof attempts per outline step (default 4)")
		stepModel  = flag.String("step-model", "", "model for outline steps (default: the first stage's model)")
		stmtLimit  = flag.Duration("stmt-timeout", 0, "time limit for proof search per statement (0 = none); when it runs out the next statement starts")
		confirm    = flag.Bool("confirm", false, "ask before proving each formalized statement")
		noExplain  = flag.Bool("no-explain", false, "skip plain-language explanations")
		noSplit    = flag.Bool("no-split", false, "treat input as a single statement")
		asJSON     = flag.Bool("json", false, "print the result as JSON")
		verbose    = flag.Bool("v", false, "print Lean feedback for failed attempts")
		interact   = flag.Bool("i", false, "interactive: keep Lean loaded and prompt for statements repeatedly")
		verify     = flag.Bool("verify", true, "independently re-check proofs at the end (kernel + axiom audit, ~30s)")
	)
	flag.Parse()

	if err := dotenv.Load(*envFile); err != nil {
		fatal("loading %s: %v", *envFile, err)
	}
	var (
		input     string
		fromStdin bool
		stdin     = bufio.NewReader(os.Stdin)
	)
	if *interact {
		input = strings.Join(flag.Args(), " ") // optional first job
	} else {
		input, fromStdin = readInput()
		if strings.TrimSpace(input) == "" {
			fatal("no input: pass statements as arguments or on stdin (or use -i)")
		}
	}

	// Startup can be interrupted with Ctrl-C.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	router := llm.NewRouterFromEnv(llm.RouterOptions{ClaudeCLI: true, ClaudeBin: *claudeBin, ClaudeCLIFree: *claudeFree})
	prover, aux, err := router.ResolveModels(*model, *auxModel)
	if err != nil {
		fatal("%v", err)
	}
	*model = prover
	models := llm.ModelsFor(prover, aux)
	rotating = len(llm.ModelList(prover)) > 1
	progress("models: prover=%s aux=%s", prover, aux)
	used := append(llm.ModelList(prover), llm.ModelList(aux)...)
	if *stepModel != "" {
		if err := router.Check(*stepModel); err != nil {
			fatal("-step-model: %v", err)
		}
		progress("outline steps: %s", *stepModel)
		used = append(used, llm.ModelList(*stepModel)...)
	}
	seen := map[string]bool{}
	for _, m := range used {
		if seen[m] {
			continue
		}
		seen[m] = true
		switch p, _ := llm.SplitModel(m); p {
		case llm.ProviderClaudeCLI:
			progress("%s runs through %s on its logged-in subscription", m, *claudeBin)
		case llm.Provider9Router, llm.ProviderOpenAI:
			progress("%s: prices unknown, counted as $0 (-budget does not limit it)", m)
		}
	}
	var stages []pipeline.Stage // nil = default ladder on *model
	if *effort != "" {
		stages = []pipeline.Stage{{Name: *effort, Spec: llm.ModelSpec{Model: *model, Effort: llm.Effort(*effort)}, Sessions: 1, Attempts: 6}}
	} else {
		var err error
		if stages, err = pipeline.NamedStages(*model, strings.Split(*stagesArg, ",")); err != nil {
			fatal("%v", err)
		}
	}
	leanVersion := "Lean 4 + Mathlib"
	if tc, err := os.ReadFile(filepath.Join(*leanDir, "lean-toolchain")); err == nil {
		v := strings.TrimSpace(string(tc))
		v = v[strings.LastIndex(v, ":")+1:]
		leanVersion = fmt.Sprintf("Lean %s, Mathlib %s", v, v)
	}
	agent := llm.NewAgent(router, llm.Options{Models: models, LeanVersion: leanVersion, BudgetUSD: *budget})

	progress("starting %d Lean worker(s) (imports Mathlib)...", *workers)
	t0 := time.Now()
	sb := lean.Sandbox{Kind: lean.SandboxKind(*sandbox), MemoryMax: *sbMem, TasksMax: *sbTasks}
	if sb.Kind == lean.SandboxNone {
		sb = lean.Sandbox{Kind: lean.SandboxNone}
	}
	pool, err := lean.NewPool(ctx, lean.PoolConfig{
		Config:      lean.Config{ProjectDir: *leanDir, Sandbox: sb},
		Size:        *workers,
		MaxCommands: 500,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		fatal("lean: %v", err)
	}
	defer pool.Close()
	progress("Lean ready in %s", time.Since(t0).Round(100*time.Millisecond))

	src := pipeline.PoolSource{Pool: pool} // each job gets fresh, discarded workers
	var verifier pipeline.Verifier
	if *verify {
		v, err := lean.NewVerifier(ctx, lean.VerifierConfig{Config: lean.Config{ProjectDir: *leanDir, Sandbox: sb}})
		if err != nil {
			fatal("verifier: %v", err)
		}
		verifier = v
	}
	var hints *pipeline.NameHints
	if !*noHints {
		hints = &pipeline.NameHints{}
		go loadNameHints(ctx, lean.Config{ProjectDir: *leanDir, Sandbox: sb}, hints)
	}
	popts := pipeline.Options{
		Verifier:             verifier,
		Stages:               stages,
		MaxProofAttempts:     *attempts,
		ParallelSessions:     *parallel,
		SequentialStages:     *sequential,
		ParallelStatements:   *parStmts,
		NoAutomation:         *noAuto,
		NoDisprove:           *noDisprove,
		SkipSplit:            *noSplit,
		NoExplain:            *noExplain,
		StatementTimeout:     *stmtLimit,
		NoPlan:               *noPlan,
		MaxFormalizeAttempts: *formTries,
		PlanFirst:            *planFirst,
		PlanAttempts:         *planTries,
		StepAttempts:         *stepTries,
		StepModel:            *stepModel,
	}
	if hints != nil {
		popts.Suggester = hints
	}
	hooks := pipeline.Hooks{OnEvent: func(e pipeline.Event) { printEvent(e, *verbose) }}
	if *confirm {
		hooks.Confirm = terminalConfirm(stdin, fromStdin)
	}
	stop() // from here on, each job installs its own Ctrl-C handler

	// runJob runs one input; Ctrl-C cancels just this job.
	runJob := func(input string) error {
		jctx, jstop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer jstop()
		jctx, cancel := context.WithTimeout(jctx, *timeout)
		defer cancel()
		checker, release, err := src.JobChecker(jctx)
		if err != nil {
			return err
		}
		defer release()
		res, err := pipeline.New(agent, checker, popts).Run(jctx, input, hooks)
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(res)
		} else {
			printResult(res)
		}
		return err
	}

	if !*interact {
		if err := runJob(input); err != nil {
			fatal("%v", err)
		}
		return
	}

	fmt.Fprintln(os.Stderr, "Interactive mode. One input per line (end a line with \\ to continue it).")
	fmt.Fprintln(os.Stderr, "Ctrl-C cancels the running job; :q or Ctrl-D quits.")
	for {
		if strings.TrimSpace(input) != "" {
			if err := runJob(input); err != nil {
				progress("job ended: %v", err)
			}
			usd, calls := agent.Spent()
			progress("session total: $%.4f over %d LLM calls (budget $%.2f)", usd, calls, *budget)
		}
		var ok bool
		input, ok = promptInput(stdin)
		if !ok {
			fmt.Fprintln(os.Stderr)
			return
		}
	}
}

// promptInput reads one (possibly \-continued) input; ok=false on EOF or :q.
func promptInput(rd *bufio.Reader) (string, bool) {
	var parts []string
	prompt := "\nprove> "
	for {
		fmt.Fprint(os.Stderr, prompt)
		line, err := rd.ReadString('\n')
		if err != nil && line == "" {
			return "", false
		}
		line = strings.TrimRight(line, "\r\n")
		if len(parts) == 0 {
			switch strings.TrimSpace(line) {
			case ":q", ":quit", "exit", "quit":
				return "", false
			}
		}
		if cont, found := strings.CutSuffix(line, "\\"); found {
			parts = append(parts, cont)
			prompt = "  ...> "
			continue
		}
		parts = append(parts, line)
		return strings.Join(parts, "\n"), true
	}
}

func readInput() (string, bool) {
	if flag.NArg() > 0 {
		return strings.Join(flag.Args(), " "), false
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		fatal("reading stdin: %v", err)
	}
	return string(b), true
}

var start = time.Now()

// loadNameHints builds the name index for "did you mean" hints in the
// background (cached in ~/.quod/names; the first build takes minutes).
// Until it is ready, feedback simply has no hints.
func loadNameHints(ctx context.Context, cfg lean.Config, hints *pipeline.NameHints) {
	dir, err := lean.DefaultNamesCacheDir()
	if err != nil {
		progress("name hints disabled: %v", err)
		return
	}
	t0 := time.Now()
	idx, cached, err := lean.LoadNames(ctx, cfg, dir)
	if err != nil {
		if ctx.Err() == nil {
			progress("name hints disabled: %v", err)
		}
		return
	}
	hints.Set(idx)
	if cached {
		progress("name hints ready: %d declarations (cached)", idx.Len())
	} else {
		progress("name hints ready: %d declarations indexed in %s", idx.Len(), time.Since(t0).Round(100*time.Millisecond))
	}
}

func progress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[%6.1fs] %s\n", time.Since(start).Seconds(), fmt.Sprintf(format, args...))
}

// rotating is set when the prover model is a list; attempt lines then
// name the model that made them.
var rotating bool

func printEvent(e pipeline.Event, verbose bool) {
	tag := ""
	if e.Stmt > 0 {
		tag = fmt.Sprintf("stmt_%d: ", e.Stmt)
	}
	switch e.Type {
	case pipeline.EvFormalized:
		s := e.Statement
		progress("%sformalized as  theorem %s %s", tag, s.Name, oneLine(s.Signature))
		progress("%s  reads back as: %s", tag, oneLine(s.BackTranslation))
	case pipeline.EvStatementError:
		progress("%sLean rejected statement: %s", tag, firstLine(e.Message))
	case pipeline.EvAttempt:
		a := e.Attempt
		status := "✗ " + strings.Join(a.ErrorKinds, ", ")
		if a.Free {
			status += " (free)"
		}
		if a.Verified {
			status = "✓ verified"
			if a.Stage == "outline" {
				status = "✓ accepted"
			}
		}
		if a.Stage == "auto" {
			progress("%sautomation `%s` %s  (lean %s)", tag, a.Body, status, a.LeanTime.Round(time.Millisecond))
			break
		}
		tools := ""
		if a.ToolCalls > 0 {
			tools = fmt.Sprintf(", %d tool calls", a.ToolCalls)
		}
		model := ""
		if rotating {
			model = " " + a.Model
		}
		progress("%s[%s%s] attempt %d.%d %s  (llm %s, %d thinking tok%s, lean %s, $%.4f)", tag, a.Stage, model, a.Session, a.N, status,
			a.LLMTime.Round(100*time.Millisecond), a.ReasoningTokens, tools, a.LeanTime.Round(time.Millisecond), a.CostUSD)
		if verbose && !a.Verified && a.Feedback != "" {
			fmt.Fprintln(os.Stderr, indent(a.Feedback, "           │ "))
		}
	case pipeline.EvProved:
		progress("%sPROVED", tag)
	case pipeline.EvFailed:
		progress("%sFAILED: %s", tag, e.Statement.Error)
	case pipeline.EvExplained:
		// shown in the final report
	case pipeline.EvStage, pipeline.EvAutomation, pipeline.EvThinking,
		pipeline.EvRestarted, pipeline.EvGaveUp, pipeline.EvTimedOut,
		pipeline.EvPlanning, pipeline.EvPlanned, pipeline.EvStepDone:
		progress("%s%s", tag, e.Message)
	case pipeline.EvVerifying:
		progress("%s%s...", tag, e.Message)
	case pipeline.EvVerified:
		progress("%sverified: %s", tag, e.Message)
	default:
		msg := e.Message
		if msg != "" {
			msg = ": " + firstLine(msg)
		}
		progress("%s%s%s", tag, e.Type, msg)
	}
}

func printResult(res *pipeline.Result) {
	if res == nil {
		return
	}
	fmt.Println()
	for _, s := range res.Statements {
		fmt.Printf("── %s [%s] ──\n%s\n", s.Name, s.Status, s.Text)
		if s.Signature != "" {
			fmt.Printf("\nLean:  theorem %s %s\n", s.Name, oneLine(s.Signature))
			if s.BackSummary != "" {
				fmt.Printf("In short: %s\n", oneLine(s.BackSummary))
			}
			fmt.Printf("Means: %s\n", oneLine(s.BackTranslation))
			for _, c := range s.Checks {
				fmt.Printf("Check: %s\n", oneLine(c))
			}
			if s.Answer != "" {
				state := "not proved"
				switch s.Status {
				case pipeline.StatusProved:
					state = "proved"
				case pipeline.StatusDisproved:
					state = "wrong: disproved"
				}
				fmt.Printf("Answer: %s (%s)\n", oneLine(s.Answer), state)
			}
			if s.Status == pipeline.StatusDisproved {
				fmt.Printf("\nDISPROVED: the statement is false. Lean proved its negation:\n  theorem %s_false %s\n", s.Name, oneLine(s.Negation))
			}
		}
		if s.Proof != "" {
			fmt.Printf("\nProof:\n%s\n", indent(s.Proof, "  "))
		}
		if v := s.Verification; v != nil && v.OK {
			fmt.Printf("\nIndependently verified (kernel re-check; axioms: %s)\n", strings.Join(v.Axioms, ", "))
		}
		if s.Explanation != "" {
			fmt.Printf("\nExplanation:\n%s\n", indent(s.Explanation, "  "))
		}
		if s.Error != "" && s.Status != pipeline.StatusProved {
			fmt.Printf("\nError: %s\n", s.Error)
		}
		fmt.Println()
	}
	fmt.Printf("── Lean file ──\n%s\n", res.LeanFile)
	fmt.Printf("%s, $%.4f over %d LLM calls\n", res.Duration.Round(100*time.Millisecond), res.CostUSD, res.LLMCalls)
}

// terminalConfirm asks on the terminal, sharing the prompt's reader. If
// stdin carried the input, it reads answers from /dev/tty instead.
func terminalConfirm(stdin *bufio.Reader, stdinUsed bool) pipeline.ConfirmFunc {
	rd := stdin
	if stdinUsed {
		tty, err := os.Open("/dev/tty")
		if err != nil {
			fatal("-confirm needs a terminal: %v", err)
		}
		rd = bufio.NewReader(tty)
	}
	return func(ctx context.Context, p pipeline.Proposal) (pipeline.Decision, error) {
		fmt.Fprintf(os.Stderr, "\n  %s: %s\n  Lean:  theorem %s %s\n  Means: %s\n", p.Name, oneLine(p.Text), p.Name, oneLine(p.Signature), oneLine(p.BackTranslation))
		if p.Notes != "" {
			fmt.Fprintf(os.Stderr, "  Notes: %s\n", indent(p.Notes, "         ")[9:])
		}
		fmt.Fprint(os.Stderr, "  Prove this? [Enter=yes, n=skip, or type a correction]: ")
		line, err := rd.ReadString('\n')
		if err != nil && line == "" {
			return pipeline.Decision{}, err
		}
		switch ans := strings.TrimSpace(line); strings.ToLower(ans) {
		case "", "y", "yes":
			return pipeline.Decision{Accept: true}, nil
		case "n", "no":
			return pipeline.Decision{}, nil
		default:
			return pipeline.Decision{Correction: ans}, nil
		}
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func indent(s, p string) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range ls {
		ls[i] = p + ls[i]
	}
	return strings.Join(ls, "\n")
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "prove: "+format+"\n", args...)
	os.Exit(1)
}
