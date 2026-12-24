// Command server runs the HTTP API: it loads Lean once, then serves jobs.
//
//	go run ./cmd/server -addr 127.0.0.1:8080
//	curl -s localhost:8080/v1/jobs -d '{"input":"For all real x, x^2 >= 0."}'
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/dotenv"
	"mathprover/internal/jobs"
	"mathprover/internal/lean"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
	"mathprover/internal/server"
)

func main() {
	var (
		addr            = flag.String("addr", "127.0.0.1:8080", "listen address")
		leanDir         = flag.String("lean-dir", "lean_env", "Lake project with Mathlib")
		envFile         = flag.String("env", ".env", "dotenv file (provider keys, PROVER_MODEL, AUX_MODEL)")
		authMode        = flag.String("auth", "keys", "client authentication: keys (server-issued access keys) | none (development only)")
		dbPath          = flag.String("db", "quod.db", "SQLite database with access keys (manage with: quod-admin keys ...)")
		proxies         = flag.String("trusted-proxies", "", "comma-separated CIDRs/addresses of reverse proxies whose CF-Connecting-IP / X-Forwarded-For are trusted (e.g. 127.0.0.1,::1 for a local cloudflared)")
		corsOrigins     = flag.String("cors-origins", "", "comma-separated browser origins allowed to call the API (e.g. https://user.github.io)")
		sessionKey      = flag.String("session-key", "", "issue short-lived sessions (POST /v1/session) to browsers that pass a Cloudflare Turnstile check, acting as the access key with this name (needs QUOD_TURNSTILE_SECRET); empty = off")
		sessionTTL      = flag.Duration("session-ttl", time.Hour, "lifetime of a session from -session-key")
		userKey         = flag.String("user-key", "", "let people sign in with GitHub/Google (needs -public-url and QUOD_GITHUB_CLIENT_ID/_SECRET and/or QUOD_GOOGLE_CLIENT_ID/_SECRET); signed-in users get the limits of the access key with this name, counted per user; empty = off")
		publicURL       = flag.String("public-url", "", "the server's public base URL, e.g. https://host; sign-in callbacks are <public-url>/v1/auth/<provider>/callback")
		loginTTL        = flag.Duration("login-ttl", 30*24*time.Hour, "how long a sign-in lasts")
		rateUnauth      = flag.Float64("rate-unauth", 20, "requests per minute per client IP without a valid key")
		rateKey         = flag.Float64("rate-key", 120, "requests per minute per access key")
		maxJobsKey      = flag.Int("max-jobs-per-key", 2, "queued + running jobs per access key")
		maxStreams      = flag.Int("max-streams-per-key", 8, "open event streams per access key")
		workers         = flag.Int("workers", 2, "warm Lean REPL workers; each job leases one and it is discarded afterwards (~0.5-1GB private RAM each + ~5GB shared)")
		sandboxKind     = flag.String("sandbox", "bwrap", "Lean process isolation: bwrap | none (none only for trusted input)")
		chatWorkers     = flag.Int("chat-workers", 1, "extra Lean workers for the chat assistant (Mathlib search, running snippets); 0 = the assistant has no Lean")
		chatMem         = flag.String("chat-sandbox-mem", "4G", "memory limit per chat or research worker; empty = none")
		sandboxMem      = flag.String("sandbox-mem", "10G", "memory limit per Lean worker (systemd scope); empty = none")
		sandboxPids     = flag.Int("sandbox-tasks", 256, "process/thread limit per Lean worker; 0 = none")
		maxRunning      = flag.Int("max-running", 2, "jobs running at once")
		maxQueued       = flag.Int("max-queued", 32, "jobs waiting before 429")
		model           = flag.String("model", "", "prover model, PROVIDER:MODEL (deepseek, 9router, openai, anthropic; default: PROVER_MODEL, else deepseek-flash)")
		auxModel        = flag.String("aux-model", "", "model for splitting, formalizing, back-translation and explanations (default: AUX_MODEL, else deepseek-flash)")
		allowCLI        = flag.Bool("allow-claude-cli", false, "allow claude-cli: models (the logged-in Claude Code subscription of the account running the server); personal use only: never on a server other people have keys for")
		claudeBin       = flag.String("claude-bin", "claude", "Claude Code CLI for claude-cli: models")
		allowProver     = flag.String("allowed-provers", "", "extra prover models clients may choose per job, comma-separated (default: ALLOWED_PROVERS; the default prover is always allowed)")
		visionModel     = flag.String("vision-model", "", "model that reads images of problems (POST /v1/transcribe), e.g. 9router:cx/gpt-6.2-sol (default: VISION_MODEL; empty = off)")
		allowAux        = flag.String("allowed-aux", "", "extra aux models clients may choose per job, comma-separated (default: ALLOWED_AUX; the default aux model is always allowed)")
		effort          = flag.String("effort", "", "single stage at this effort (none|low|high|max) instead of the ladder")
		stagesArg       = flag.String("stages", strings.Join(pipeline.DefaultStageNames, ","), "proof-search ladder: comma-separated presets (fast, tools, tools-low, think, deep, deep-tools)")
		noAuto          = flag.Bool("no-auto", false, "skip trying automation tactics before the LLM")
		noHints         = flag.Bool("no-name-hints", false, "do not suggest similar declaration names for unknown identifiers")
		research        = flag.Bool("research", false, "search Mathlib for useful lemmas alongside each proof search (jobs can choose with \"research\")")
		webModel        = flag.String("web-model", "", "model that searches the web for known solutions when a job asks for it, e.g. 9router:cx/gpt-6.2-sol (only GPT through 9router can); empty = not offered. Statements then reach the search provider")
		researchWorkers = flag.Int("research-workers", 2, "extra Lean workers for the lookups of -research, limited by -chat-sandbox-mem; 0 = use the worker of the job, where they wait for proof checks")
		namesDir        = flag.String("names-cache", "", "directory for the cached declaration-name index (default ~/.quod/names)")
		jobBudget       = flag.Float64("job-budget", 0.25, "default USD budget per job")
		maxBudget       = flag.Float64("max-job-budget", 1.00, "max USD budget a client may request")
		dailyBudget     = flag.Float64("daily-budget", 5.00, "USD cap across all jobs per UTC day (<0 = unlimited)")
		jobTimeout      = flag.Duration("job-timeout", 30*time.Minute, "max duration of one job")
		formTries       = flag.Int("formalize-attempts", 0, "Lean-rejected formalizations before giving up (default 3)")
		noPlan          = flag.Bool("no-plan", false, "no proof-outline stage after the ladder fails")
		stmtTimeout     = flag.Duration("stmt-timeout", 0, "time limit for proof search per statement (0 = none)")
		grace           = flag.Duration("grace", 30*time.Second, "on shutdown, wait this long for running jobs")
		verify          = flag.Bool("verify", true, "independently re-check every proof in fresh sandboxes (kernel + axiom audit)")
	)
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)

	if err := dotenv.Load(*envFile); err != nil {
		fatal(log, "loading env file", err)
	}
	if err := checkAuthMode(*authMode, *addr); err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(2)
	}
	trust, err := server.ParseTrustedProxies(*proxies)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(2)
	}
	cors, err := server.ParseCORSOrigins(*corsOrigins)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(2)
	}
	var authn auth.Authenticator
	var sessions *auth.Sessions
	var challenge auth.Challenge
	var oauth *auth.OAuth
	var logins *auth.Logins
	var history *jobs.History
	switch *authMode {
	case "keys":
		store, err := auth.OpenKeyStore(*dbPath)
		if err != nil {
			fatal(log, "access keys", err)
		}
		defer store.Close()
		if n, err := store.ActiveKeys(); err != nil {
			fatal(log, "access keys", err)
		} else if n == 0 {
			log.Warn("no access keys yet: every API request will be rejected; create one with `quod-admin keys create --name NAME`", "db", *dbPath)
		}
		authn = store
		if *sessionKey != "" {
			secret := os.Getenv("QUOD_TURNSTILE_SECRET")
			if secret == "" {
				fatal(log, "sessions", errors.New("-session-key needs QUOD_TURNSTILE_SECRET (Cloudflare Turnstile secret key) in the environment or -env file"))
			}
			if _, err := store.Active(context.Background(), *sessionKey); err != nil {
				log.Warn("session key not found yet; sessions fail until it exists", "key", *sessionKey, "err", err)
			}
			sessions = &auth.Sessions{Next: store, Lookup: auth.KeyPrincipal(store), TTL: *sessionTTL}
			challenge = &auth.Turnstile{Secret: secret}
			authn = sessions
			log.Info("sessions enabled", "key", *sessionKey, "ttl", *sessionTTL)
		}
		if *userKey != "" {
			oauth, err = signIn(store, *publicURL, *loginTTL)
			if err != nil {
				fatal(log, "sign-in", err)
			}
			if _, err := store.Active(context.Background(), *userKey); err != nil {
				log.Warn("user key not found yet; signed-in requests fail until it exists", "key", *userKey, "err", err)
			}
			logins = &auth.Logins{Store: store, Template: *userKey, Next: authn}
			authn = logins
			if history, err = jobs.NewHistory(store.DB()); err != nil {
				fatal(log, "job history", err)
			}
			names := []string{}
			for _, p := range oauth.Providers {
				names = append(names, p.Name)
			}
			log.Info("sign-in enabled", "providers", names, "key", *userKey, "login_ttl", *loginTTL)
		}
	case "none":
		log.Warn("authentication disabled (-auth none): development only, localhost only")
	}

	// claude-cli bills the logged-in Claude subscription of the account the
	// server runs as. A subscription is for its owner's personal use, so it
	// is off unless the operator opts in for a server only they use.
	router := llm.NewRouterFromEnv(llm.RouterOptions{ClaudeCLI: *allowCLI, ClaudeBin: *claudeBin})
	if *allowCLI {
		if router.Providers[llm.ProviderClaudeCLI] == nil {
			fmt.Fprintf(os.Stderr, "server: -allow-claude-cli: %s not found in PATH\n", *claudeBin)
			os.Exit(2)
		}
		log.Warn("claude-cli enabled: jobs may run on this account's personal Claude subscription; only give access keys to yourself")
	}
	prover, aux, err := router.ResolveModels(*model, *auxModel)
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(2)
	}
	if *webModel != "" {
		if !llm.CanSearchWeb(*webModel) {
			fatal(log, "-web-model", fmt.Errorf("%q cannot search the web", *webModel))
		}
		if err := router.Check(*webModel); err != nil {
			fatal(log, "-web-model", err)
		}
	}
	*model = prover
	models := llm.ModelsFor(prover, aux)
	allowedProvers := splitList(firstNonEmpty(*allowProver, os.Getenv("ALLOWED_PROVERS")))
	allowedAux := splitList(firstNonEmpty(*allowAux, os.Getenv("ALLOWED_AUX")))
	for _, m := range append(slices.Clone(allowedProvers), allowedAux...) {
		if err := router.Check(m); err != nil {
			fmt.Fprintln(os.Stderr, "server: allowed model:", err)
			os.Exit(2)
		}
	}
	log.Info("models", "prover", prover, "aux", aux, "allowed_provers", allowedProvers, "allowed_aux", allowedAux, "providers", router.Configured())
	all := append(append(llm.ModelList(prover), llm.ModelList(aux)...), append(allowedProvers, allowedAux...)...)
	seen := map[string]bool{}
	for _, m := range all {
		if seen[m] {
			continue
		}
		seen[m] = true
		if p, _ := llm.SplitModel(m); p == llm.Provider9Router || p == llm.ProviderOpenAI {
			log.Warn("model prices unknown: its calls count as $0, so job and daily budgets do not limit it", "model", m)
		}
	}
	stages, err := pipeline.NamedStages(*model, strings.Split(*stagesArg, ","))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if *effort != "" {
		stages = []pipeline.Stage{{Name: *effort, Spec: llm.ModelSpec{Model: *model, Effort: llm.Effort(*effort)}, Sessions: 1, Attempts: 6}}
	}

	// Listen first so /healthz answers while Lean loads; job endpoints
	// return 503 until the pool is ready.
	srv := &server.Server{Auth: authn, Log: log, Proxies: trust, CORS: cors,
		Sessions: sessions, Challenge: challenge, SessionKey: *sessionKey, OAuth: oauth, Logins: logins,
		Limits: server.Limits{UnauthPerMin: *rateUnauth, KeyPerMin: *rateKey, MaxStreamsPerKey: *maxStreams}}
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    64 << 10,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: SSE streams are long-lived; handlers set
		// per-write deadlines instead.
	}
	baseCtx := server.ShutdownContext(httpSrv)
	httpSrv.BaseContext = func(net.Listener) context.Context { return baseCtx }

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fatal(log, "listen", err)
	}
	log.Info("listening", "addr", ln.Addr().String(), "auth", *authMode)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal(log, "http server", err)
		}
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("starting Lean workers", "workers", *workers, "sandbox", *sandboxKind)
	t0 := time.Now()
	sb := sandboxConfig(*sandboxKind, *sandboxMem, *sandboxPids)
	if sb.Kind == lean.SandboxNone {
		log.Warn("Lean sandbox disabled: model-written Lean can read files and secrets on this host")
	}
	pool, err := lean.NewPool(sigCtx, lean.PoolConfig{
		Config:      lean.Config{ProjectDir: *leanDir, Sandbox: sb},
		Size:        *workers,
		MaxCommands: 500,
		Logger:      log,
	})
	if err != nil {
		fatal(log, "lean pool", err)
	}
	// Workers of their own, so that neither the chat nor research waits for
	// a job's proof checks, or the other way round.
	scratch := func(name string, size int) *lean.Scratch {
		if size <= 0 {
			return nil
		}
		csb := sb
		if sb.Kind != lean.SandboxNone {
			csb.MemoryMax = *chatMem
		}
		p, err := lean.NewPool(sigCtx, lean.PoolConfig{
			Config: lean.Config{ProjectDir: *leanDir, Sandbox: csb}, Size: size, MaxCommands: 500, Logger: log.With("pool", name)})
		if err != nil {
			fatal(log, "lean "+name+" pool", err)
		}
		return &lean.Scratch{Pool: p}
	}
	var chatLean jobs.ChatLean
	if c := scratch("chat", *chatWorkers); c != nil {
		defer c.Pool.Close()
		chatLean = c
	}
	var lookup pipeline.Lookup
	if l := scratch("research", *researchWorkers); l != nil {
		defer l.Pool.Close()
		l.Wait = 45 * time.Second
		lookup = l
	}
	log.Info("Lean ready", "startup", time.Since(t0).Round(100*time.Millisecond))

	var verifier pipeline.Verifier
	if *verify {
		v, err := lean.NewVerifier(sigCtx, lean.VerifierConfig{Config: lean.Config{ProjectDir: *leanDir, Sandbox: sb}})
		if err != nil {
			fatal(log, "verifier", err)
		}
		verifier = v
	} else {
		log.Warn("independent verification disabled: results rely on the in-job check only")
	}

	var suggester pipeline.Suggester
	if !*noHints {
		hints := &pipeline.NameHints{}
		suggester = hints
		go func() {
			dir := *namesDir
			if dir == "" {
				d, err := lean.DefaultNamesCacheDir()
				if err != nil {
					log.Warn("name hints disabled", "err", err)
					return
				}
				dir = d
			}
			t0 := time.Now()
			idx, cached, err := lean.LoadNames(sigCtx, lean.Config{ProjectDir: *leanDir, Sandbox: sb}, dir)
			if err != nil {
				if sigCtx.Err() == nil {
					log.Warn("name hints disabled", "err", err)
				}
				return
			}
			hints.Set(idx)
			log.Info("name hints ready", "declarations", idx.Len(), "cached", cached, "took", time.Since(t0).Round(100*time.Millisecond))
		}()
	}

	library := &pipeline.Library{}
	go loadLibrary(sigCtx, log, library, lean.Config{ProjectDir: *leanDir, Sandbox: sb}, *namesDir)

	mgr := jobs.NewManager(jobs.Deps{
		Chatter:     router,
		Checkers:    pipeline.PoolSource{Pool: pool},
		ChatLean:    chatLean,
		Verifier:    verifier,
		Suggester:   suggester,
		Library:     library,
		Lookup:      lookup,
		Models:      models,
		LeanVersion: leanVersion(*leanDir),
		History:     history,
	}, jobs.Config{
		MaxRunning:        *maxRunning,
		Research:          *research,
		WebModel:          *webModel,
		MaxQueued:         *maxQueued,
		MaxActivePerKey:   *maxJobsKey,
		DefaultBudgetUSD:  *jobBudget,
		MaxBudgetUSD:      *maxBudget,
		DailyBudgetUSD:    *dailyBudget,
		JobTimeout:        *jobTimeout,
		StatementTimeout:  *stmtTimeout,
		NoPlan:            *noPlan,
		FormalizeAttempts: *formTries,
		Stages:            stages,
		AllowedProvers:    allowedProvers,
		AllowedAux:        allowedAux,
		VisionModel:       firstNonEmpty(*visionModel, os.Getenv("VISION_MODEL")),
		NoAutomation:      *noAuto,
	})
	srv.SetManager(mgr)

	// Server-wide numbers are not exposed over the API; log them instead.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				st := mgr.Stats()
				log.Info("stats", "active_jobs", st.Active, "jobs_kept", st.Jobs, "daily_spent_usd", fmt.Sprintf("%.4f", st.DailySpentUSD))
			case <-sigCtx.Done():
				return
			}
		}
	}()

	<-sigCtx.Done()
	stop() // a second Ctrl-C kills immediately
	log.Info("shutting down", "grace", *grace)

	gctx, cancel := context.WithTimeout(context.Background(), *grace)
	defer cancel()
	if err := mgr.Shutdown(gctx); err != nil {
		log.Warn("canceled unfinished jobs", "err", err)
	}
	hctx, hcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer hcancel()
	_ = httpSrv.Shutdown(hctx)
	pool.Close()
	log.Info("bye")
}

func sandboxConfig(kind, mem string, tasks int) lean.Sandbox {
	switch lean.SandboxKind(kind) {
	case lean.SandboxNone:
		return lean.Sandbox{Kind: lean.SandboxNone}
	case lean.SandboxBwrap:
		return lean.Sandbox{Kind: lean.SandboxBwrap, MemoryMax: mem, TasksMax: tasks}
	default:
		fmt.Fprintf(os.Stderr, "unknown -sandbox %q (want bwrap or none)\n", kind)
		os.Exit(2)
		return lean.Sandbox{}
	}
}

func leanVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "lean-toolchain"))
	if err != nil {
		return "Lean 4 + Mathlib"
	}
	v := strings.TrimSpace(string(b))
	v = v[strings.LastIndex(v, ":")+1:]
	return fmt.Sprintf("Lean %s, Mathlib %s", v, v)
}

// checkAuthMode refuses to serve without authentication anywhere but on a
// loopback address.
func checkAuthMode(mode, addr string) error {
	switch mode {
	case "keys":
		return nil
	case "none":
		if !isLoopback(addr) {
			return fmt.Errorf("-auth none is only allowed on a loopback address (got %q); use -auth keys", addr)
		}
		return nil
	default:
		return fmt.Errorf("unknown -auth %q (want keys or none)", mode)
	}
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func fatal(log *slog.Logger, what string, err error) {
	log.Error(what, "err", err)
	os.Exit(1)
}

// splitList splits a comma-separated flag value. Rotation lists cannot be
// offered per job; each entry is one model.
func splitList(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// signIn configures the OAuth providers whose client id and secret are in
// the environment.
func signIn(store *auth.KeyStore, publicURL string, ttl time.Duration) (*auth.OAuth, error) {
	u, err := url.Parse(publicURL)
	if publicURL == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("-user-key needs -public-url like https://host")
	}
	base := strings.TrimRight(publicURL, "/")
	o := &auth.OAuth{Store: store, LoginTTL: ttl,
		Callback: func(p string) string { return base + "/v1/auth/" + p + "/callback" }}
	for _, p := range []struct {
		env  string
		make func(id, secret string) *auth.Provider
	}{{"GITHUB", auth.GitHub}, {"GOOGLE", auth.Google}} {
		id, secret := os.Getenv("QUOD_"+p.env+"_CLIENT_ID"), os.Getenv("QUOD_"+p.env+"_CLIENT_SECRET")
		switch {
		case id != "" && secret != "":
			o.Providers = append(o.Providers, p.make(id, secret))
		case id != "" || secret != "":
			return nil, fmt.Errorf("QUOD_%s_CLIENT_ID and QUOD_%s_CLIENT_SECRET must both be set", p.env, p.env)
		}
	}
	if len(o.Providers) == 0 {
		return nil, errors.New("-user-key needs QUOD_GITHUB_CLIENT_ID/_SECRET or QUOD_GOOGLE_CLIENT_ID/_SECRET")
	}
	return o, nil
}

// loadLibrary loads the theorem index for research, building it the first
// time.
func loadLibrary(ctx context.Context, log *slog.Logger, l *pipeline.Library, cfg lean.Config, dir string) {
	var err error
	if dir == "" {
		dir, err = lean.DefaultNamesCacheDir()
	}
	t0 := time.Now()
	if err == nil {
		var idx *lean.TheoremIndex
		var cached bool
		if idx, cached, err = lean.LoadTheorems(ctx, cfg, dir); err == nil {
			l.Set(idx)
			log.Info("theorem index ready", "theorems", idx.Len(), "cached", cached, "took", time.Since(t0).Round(100*time.Millisecond))
			return
		}
	}
	if ctx.Err() == nil {
		log.Warn("no theorem index: research searches by name only", "err", err)
	}
}
