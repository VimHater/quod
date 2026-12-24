package jobs

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

var (
	ErrNotFound    = errors.New("job not found")
	ErrQueueFull   = errors.New("too many jobs queued")
	ErrClosed      = errors.New("server is shutting down")
	ErrInvalid     = errors.New("invalid request")
	ErrDailyBudget = errors.New("daily LLM budget exhausted")
	ErrOwnerBusy   = errors.New("too many active jobs for this key")
	ErrDailyJobs   = errors.New("daily job limit reached for this key")
	// ErrModelNotAllowed: the caller's key may not use a requested model.
	ErrModelNotAllowed = errors.New("model not allowed for this key")
)

// Deps are the shared resources every job uses.
type Deps struct {
	Chatter     llm.Chatter            // one HTTP client shared by all jobs
	Checkers    pipeline.CheckerSource // per-job Lean access; PoolSource isolates jobs
	ChatLean    ChatLean               // Lean for the chat assistant; nil = it has none
	Verifier    pipeline.Verifier      // independent final check; nil disables it
	Suggester   pipeline.Suggester     // name hints for unknown identifiers; nil disables them
	Library     *pipeline.Library      // theorem index for research; nil = none
	Lookup      pipeline.Lookup        // Lean workers for research; nil = it uses the job's
	Models      llm.Models
	LeanVersion string
	History     *History // stores signed-in users' jobs; nil disables it
}

// Config bounds what clients can ask for. Zero values take defaults.
type Config struct {
	MaxRunning       int     // concurrent jobs; default 2
	MaxQueued        int     // waiting jobs before ErrQueueFull; default 32
	MaxActivePerKey  int     // queued + running jobs per principal; default 2
	MaxInputBytes    int     // default 8192
	MaxStatements    int     // per job; default 10
	DefaultBudgetUSD float64 // default 0.25
	MaxBudgetUSD     float64 // default 1.00
	DailyBudgetUSD   float64 // across all jobs, per UTC day; default 5.00; <0 = unlimited
	MaxAttempts      int     // default 12
	MaxParallel      int     // default 4
	// MaxParallelStatements caps Options.ParallelStatements; default
	// pipeline.DefaultParallelStatements.
	MaxParallelStatements int
	JobTimeout            time.Duration    // default 30m
	StatementTimeout      time.Duration    // proof search per statement; 0 = none
	NoPlan                bool             // no proof-outline stage unless a job asks for one
	FormalizeAttempts     int              // Lean-rejected formalizations per statement; 0 = pipeline default
	MaxPlanAttempts       int              // outlines per statement a job may ask for; default 5
	Stages                []pipeline.Stage // proof-search ladder; nil = pipeline.DefaultStages
	NoAutomation          bool             // skip automation tactics before the LLM
	Research              bool             // look for library lemmas alongside proof searches, unless a job says otherwise
	WebModel              string           // searches the web for jobs with Options.Web; "" = not offered
	ConfirmTimeout        time.Duration    // default 30m
	Retention             time.Duration    // finished jobs kept; default 24h
	MaxJobs               int              // finished jobs kept; default 1000
	// AllowedProvers and AllowedAux are the models clients may choose
	// (Options.ProverModel / AuxModel) besides the defaults in Deps.Models.
	AllowedProvers []string
	AllowedAux     []string
	// VisionModel reads images of problems (Transcribe); "" turns it off.
	VisionModel string
}

// ModelChoices is what clients may pick. Defaults may be rotation lists
// ("a,b,c"); Provers and Aux list the individual models on offer: the
// entries of the default first, then the extra allowed models. A job may
// ask for one of them or a comma-separated list of them (rotation).
type ModelChoices struct {
	DefaultProver string   `json:"default_prover"`
	DefaultAux    string   `json:"default_aux"`
	Provers       []string `json:"provers"`
	Aux           []string `json:"aux"`
	// Outline defaults: DefaultPlan is "after" or "off" (Options.Plan "");
	// outline steps may use any of Provers (Options.StepModel).
	DefaultPlan     string `json:"default_plan"`
	MaxPlanAttempts int    `json:"max_plan_attempts"`
	MaxAttempts     int    `json:"max_attempts"`
	// VisionModel is set when this caller may transcribe images.
	VisionModel string `json:"vision_model,omitempty"`
	// Chat: jobs accept Options.Chat.
	Chat bool `json:"chat"`
	// MathlibSearch: GET /v1/mathlib works.
	MathlibSearch bool `json:"mathlib_search"`
	// Memory: the caller has a lemma memory (GET /v1/memory).
	Memory bool `json:"memory"`
	// ChatWeb: jobs and messages accept Options.ChatWeb.
	ChatWeb bool `json:"chat_web"`
	// WebSearch: jobs accept Options.Web.
	WebSearch bool `json:"web_search"`
}

// webSearch reports whether p's jobs may search the web.
func (m *Manager) webSearch(p *auth.Principal) bool {
	return m.cfg.WebModel != "" && (p == nil || p.ModelAllowed(m.cfg.WebModel))
}

// ModelsFor returns the models p may choose: Models narrowed to p's
// allowed models. A default that loses entries keeps the allowed ones; one
// that loses all becomes the first allowed model ("" if there is none).
func (m *Manager) ModelsFor(p *auth.Principal) ModelChoices {
	c := m.Models()
	c.WebSearch = m.webSearch(p)
	c.ChatWeb = c.WebSearch
	if p == nil || len(p.AllowedModels) == 0 {
		return c
	}
	keep := func(l []string) []string {
		var out []string
		for _, x := range l {
			if p.ModelAllowed(x) {
				out = append(out, x)
			}
		}
		return out
	}
	narrow := func(def string, offered []string) string {
		if d := keep(llm.ModelList(def)); len(d) > 0 {
			return strings.Join(d, ",")
		}
		if len(offered) > 0 {
			return offered[0]
		}
		return ""
	}
	c.Provers, c.Aux = keep(c.Provers), keep(c.Aux)
	if !p.ModelAllowed(c.VisionModel) {
		c.VisionModel = ""
	}
	c.DefaultProver, c.DefaultAux = narrow(c.DefaultProver, c.Provers), narrow(c.DefaultAux, c.Aux)
	return c
}

// Models returns the models clients may choose.
func (m *Manager) Models() ModelChoices {
	dp, da := m.deps.Models.Prove.Model, m.deps.Models.Formalize.Model
	plan := PlanAfter
	if m.cfg.NoPlan {
		plan = PlanOff
	}
	return ModelChoices{DefaultProver: dp, DefaultAux: da,
		Provers: offered(dp, m.cfg.AllowedProvers), Aux: offered(da, m.cfg.AllowedAux),
		DefaultPlan: plan, MaxPlanAttempts: m.cfg.MaxPlanAttempts, MaxAttempts: m.cfg.MaxAttempts,
		VisionModel: m.cfg.VisionModel, Chat: true,
		MathlibSearch: m.deps.ChatLean != nil}
}

func offered(def string, allowed []string) []string {
	var out []string
	for _, a := range append(llm.ModelList(def), allowed...) {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// normalizeChoice checks that every model in a requested model or list is
// offered and returns the list in canonical form ("a,b"); "" stays "".
func normalizeChoice(kind, req string, offered []string) (string, error) {
	l := llm.ModelList(req)
	for _, m := range l {
		if !slices.Contains(offered, m) {
			return "", fmt.Errorf("%w: %s model %q is not offered (choose one or more of: %s)", ErrInvalid, kind, m, strings.Join(offered, ", "))
		}
	}
	return strings.Join(l, ","), nil
}

func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&c.MaxRunning, 2)
	def(&c.MaxQueued, 32)
	def(&c.MaxActivePerKey, 2)
	def(&c.MaxInputBytes, 8192)
	def(&c.MaxStatements, 10)
	def(&c.MaxAttempts, 12)
	def(&c.MaxParallel, 4)
	def(&c.MaxParallelStatements, pipeline.DefaultParallelStatements)
	def(&c.MaxPlanAttempts, 5)
	def(&c.MaxJobs, 1000)
	if c.DefaultBudgetUSD <= 0 {
		c.DefaultBudgetUSD = 0.25
	}
	if c.MaxBudgetUSD <= 0 {
		c.MaxBudgetUSD = 1.00
	}
	if c.DailyBudgetUSD == 0 {
		c.DailyBudgetUSD = 5.00
	}
	if c.JobTimeout <= 0 {
		c.JobTimeout = 30 * time.Minute
	}
	if c.ConfirmTimeout <= 0 {
		c.ConfirmTimeout = 30 * time.Minute
	}
	if c.Retention <= 0 {
		c.Retention = 24 * time.Hour
	}
	return c
}

// Manager owns all jobs. Jobs live in memory and are lost on restart,
// except those kept in Deps.History.
type Manager struct {
	deps Deps
	cfg  Config

	base       context.Context // parent of every job; canceled on forced shutdown
	baseCancel context.CancelFunc
	sem        chan struct{} // running slots
	wg         sync.WaitGroup
	stop       chan struct{}

	mu       sync.Mutex
	jobs     map[string]*Job
	active   int // queued + running
	closed   bool
	day      string
	daySpent float64
	// ownerSpent is today's spending per principal ID.
	ownerSpent map[string]float64
	// ownerActive counts queued + running jobs per principal ID.
	ownerActive  map[string]int
	ownerWaiting map[string]int // chat jobs waiting for a slot
	// ownerJobs counts today's submitted jobs per principal ID.
	ownerJobs map[string]int
	// ownerReads counts today's image transcriptions per principal ID.
	ownerReads map[string]int
}

// NewManager starts a manager (and its janitor goroutine).
func NewManager(deps Deps, cfg Config) *Manager {
	cfg = cfg.withDefaults()
	base, cancel := context.WithCancel(context.Background())
	m := &Manager{
		deps: deps, cfg: cfg,
		base: base, baseCancel: cancel,
		sem:  make(chan struct{}, cfg.MaxRunning),
		stop: make(chan struct{}),
		jobs: map[string]*Job{},

		ownerSpent:  map[string]float64{},
		ownerActive: map[string]int{}, ownerWaiting: map[string]int{},
		ownerJobs:  map[string]int{},
		ownerReads: map[string]int{},
	}
	go m.janitor()
	return m
}

// Config returns the effective configuration.
func (m *Manager) Config() Config { return m.cfg }

// Submit validates and enqueues a job owned by owner (nil = anonymous).
func (m *Manager) Submit(input string, opts Options, owner *auth.Principal) (*Job, error) {
	return m.submit(input, opts, owner, "", nil)
}

func (m *Manager) submit(input string, opts Options, owner *auth.Principal, parent string, earlier []*pipeline.Earlier) (*Job, error) {
	if owner == nil {
		owner = auth.Anonymous
	}
	input = strings.TrimSpace(input)
	switch {
	case input == "":
		return nil, fmt.Errorf("%w: input is empty", ErrInvalid)
	case len(input) > m.cfg.MaxInputBytes:
		return nil, fmt.Errorf("%w: input is %d bytes, limit is %d", ErrInvalid, len(input), m.cfg.MaxInputBytes)
	}
	opts, err := m.checkOptions(opts, owner)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if m.active >= m.cfg.MaxRunning+m.cfg.MaxQueued {
		return nil, ErrQueueFull
	}
	// A job started from a chat waits for a slot of its owner's.
	wait := parent != "" && m.ownerActive[owner.QuotaID()] >= m.cfg.MaxActivePerKey && m.ownerWaiting[owner.QuotaID()] < maxChatWaiting
	if !wait && m.ownerActive[owner.QuotaID()] >= m.cfg.MaxActivePerKey {
		return nil, fmt.Errorf("%w (limit %d); wait for one to finish or cancel it", ErrOwnerBusy, m.cfg.MaxActivePerKey)
	}
	m.rollDayLocked()
	if owner.DailyJobs > 0 && m.ownerJobs[owner.QuotaID()] >= owner.DailyJobs {
		return nil, fmt.Errorf("%w (%d per UTC day)", ErrDailyJobs, owner.DailyJobs)
	}
	budget, err := m.budgetLocked(owner, opts.BudgetUSD)
	if err != nil {
		return nil, err
	}

	j := newJob(newID(), input, opts, budget)
	j.Parent, j.earlier = parent, earlier
	j.Submitter, j.owner = *owner, *owner
	ctx, cancel := context.WithCancel(m.base)
	j.cancel = cancel
	m.jobs[j.ID] = j
	m.active++
	if wait {
		m.ownerWaiting[owner.QuotaID()]++
	} else {
		m.ownerActive[owner.QuotaID()]++
	}
	m.ownerJobs[owner.QuotaID()]++
	m.wg.Add(1)
	go m.run(ctx, cancel, j, wait)
	return j, nil
}

// checkOptions validates opts for owner, clamps them to the limits and
// fills in defaults.
func (m *Manager) checkOptions(opts Options, owner *auth.Principal) (Options, error) {
	switch {
	case opts.BudgetUSD < 0 || opts.Attempts < 0 || opts.Parallel < 0 || opts.ParallelStatements < 0 || opts.PlanAttempts < 0 || opts.StepAttempts < 0:
		return opts, fmt.Errorf("%w: negative option", ErrInvalid)
	}
	switch opts.Plan {
	case PlanDefault, PlanAfter, PlanFirst, PlanOff:
	default:
		return opts, fmt.Errorf("%w: plan must be one of after, first, off", ErrInvalid)
	}
	choices := m.Models()
	var err error
	if opts.ProverModel, err = normalizeChoice("prover", opts.ProverModel, choices.Provers); err != nil {
		return opts, err
	}
	if opts.AuxModel, err = normalizeChoice("aux", opts.AuxModel, choices.Aux); err != nil {
		return opts, err
	}
	if opts.StepModel, err = normalizeChoice("step", opts.StepModel, choices.Provers); err != nil {
		return opts, err
	}
	if len(owner.AllowedModels) > 0 {
		// A restricted key never falls back to a default it may not use:
		// pin the narrowed defaults, then check every model the job names.
		mine := m.ModelsFor(owner)
		if opts.ProverModel == "" {
			opts.ProverModel = mine.DefaultProver
		}
		if opts.AuxModel == "" {
			opts.AuxModel = mine.DefaultAux
		}
		if opts.ProverModel == "" || opts.AuxModel == "" {
			return opts, fmt.Errorf("%w: no offered model is allowed for %s", ErrModelNotAllowed, owner.Name)
		}
		for _, l := range []string{opts.ProverModel, opts.AuxModel, opts.StepModel} {
			for _, x := range llm.ModelList(l) {
				if !owner.ModelAllowed(x) {
					return opts, fmt.Errorf("%w: %q (allowed: %s)", ErrModelNotAllowed, x, strings.Join(owner.AllowedModels, ", "))
				}
			}
		}
	}
	opts.PlanAttempts = min(opts.PlanAttempts, m.cfg.MaxPlanAttempts)
	opts.StepAttempts = min(opts.StepAttempts, m.cfg.MaxAttempts)
	// 0 keeps the pipeline's stage ladder; > 0 overrides every stage.
	opts.Attempts = min(opts.Attempts, m.cfg.MaxAttempts)
	opts.Parallel = min(opts.Parallel, m.cfg.MaxParallel)
	if opts.ParallelStatements == 0 || opts.ParallelStatements > m.cfg.MaxParallelStatements {
		opts.ParallelStatements = m.cfg.MaxParallelStatements
	}
	if opts.BudgetUSD == 0 {
		opts.BudgetUSD = m.cfg.DefaultBudgetUSD
	}
	opts.BudgetUSD = min(opts.BudgetUSD, m.cfg.MaxBudgetUSD)
	return opts, nil
}

// budgetLocked returns how much of want owner may still spend today (m.mu
// held). The daily caps are approximate: concurrent jobs may together
// overshoot by about one job's budget.
func (m *Manager) budgetLocked(owner *auth.Principal, want float64) (float64, error) {
	m.rollDayLocked()
	if m.cfg.DailyBudgetUSD > 0 {
		left := m.cfg.DailyBudgetUSD - m.daySpent
		if left <= 0 {
			return 0, ErrDailyBudget
		}
		want = min(want, left)
	}
	if owner.DailyBudgetUSD > 0 {
		left := owner.DailyBudgetUSD - m.ownerSpent[owner.QuotaID()]
		if left <= 0 {
			return 0, fmt.Errorf("%w for %s", ErrDailyBudget, owner.Name)
		}
		want = min(want, left)
	}
	return want, nil
}

// charge books LLM spending against owner's and the server's day.
func (m *Manager) charge(owner *auth.Principal, usd float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDayLocked()
	m.daySpent += usd
	m.ownerSpent[owner.QuotaID()] += usd
}

// run runs j to its end; wait means that it first needs a slot of its
// submitter's.
func (m *Manager) run(ctx context.Context, cancel context.CancelFunc, j *Job, wait bool) {
	defer m.wg.Done()
	defer cancel()
	slot := !wait
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.active--
		if !slot {
			return
		}
		if m.ownerActive[j.Submitter.QuotaID()]--; m.ownerActive[j.Submitter.QuotaID()] <= 0 {
			delete(m.ownerActive, j.Submitter.QuotaID())
		}
	}()
	m.save(j) // so a crash leaves a trace of it
	defer m.save(j)
	if wait {
		if slot = m.waitForSlot(ctx, j); !slot {
			j.finish(nil, ctx.Err(), m.base.Err() != nil)
			return
		}
	}
	ctx, stop := context.WithTimeout(ctx, m.cfg.JobTimeout)
	defer stop()

	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		j.finish(nil, ctx.Err(), m.base.Err() != nil)
		return
	}

	j.mu.Lock()
	j.started = time.Now()
	j.setStateLocked(StateRunning)
	j.mu.Unlock()

	checker, release, err := m.deps.Checkers.JobChecker(ctx)
	if err != nil {
		j.finish(nil, fmt.Errorf("lean: %w", err), m.base.Err() != nil)
		return
	}
	defer release() // the job's workers are discarded, never reused
	remember, memory := m.memoryFor(j)

	models, stages := m.deps.Models, m.cfg.Stages
	if a := j.Options.AuxModel; a != "" {
		models.Split.Model, models.Formalize.Model, models.Back.Model, models.Explain.Model = a, a, a, a
	}
	if pm := j.Options.ProverModel; pm != "" {
		models.Prove.Model = pm
		if stages == nil {
			stages = pipeline.DefaultStages(pm)
		} else {
			stages = slices.Clone(stages)
			for i := range stages {
				stages[i].Spec.Model = pm
			}
		}
	}
	agent := llm.NewAgent(m.deps.Chatter, llm.Options{
		Models: models, LeanVersion: m.deps.LeanVersion, BudgetUSD: j.BudgetUSD,
	})
	research := m.cfg.Research
	if j.Options.Research != nil {
		research = *j.Options.Research
	}
	web := ""
	if j.Options.Web && m.webSearch(&j.Submitter) {
		web = m.cfg.WebModel
	}
	p := pipeline.New(agent, checker, pipeline.Options{
		WebModel:             web,
		NoRepair:             j.Options.NoRepair,
		Stages:               stages,
		NoAutomation:         m.cfg.NoAutomation,
		MaxProofAttempts:     j.Options.Attempts,
		ParallelSessions:     j.Options.Parallel,
		ParallelStatements:   j.Options.ParallelStatements,
		SkipSplit:            j.Options.NoSplit,
		Questions:            j.Options.Chat,
		NoExplain:            j.Options.NoExplain,
		NoDisprove:           j.Options.NoDisprove,
		MaxStatements:        m.cfg.MaxStatements,
		StatementTimeout:     m.cfg.StatementTimeout,
		NoPlan:               j.Options.Plan == PlanOff || (m.cfg.NoPlan && j.Options.Plan == PlanDefault),
		PlanFirst:            j.Options.Plan == PlanFirst,
		PlanAttempts:         j.Options.PlanAttempts,
		StepAttempts:         j.Options.StepAttempts,
		StepModel:            j.Options.StepModel,
		MaxFormalizeAttempts: m.cfg.FormalizeAttempts,
		Verifier:             m.deps.Verifier,
		Suggester:            m.deps.Suggester,
		Earlier:              j.earlier,
		Remember:             remember,
		Memory:               memory,
		Research:             research,
		Library:              m.deps.Library,
		Lookup:               m.deps.Lookup,
	})
	hooks := pipeline.Hooks{OnEvent: j.onPipelineEvent}
	if j.Options.Confirm {
		hooks.Confirm = j.confirmFunc(m.cfg.ConfirmTimeout)
	}
	res, err := p.Run(ctx, j.Input, hooks)

	usd, _ := agent.Spent()
	m.charge(&j.Submitter, usd)
	if err == nil && res.Question {
		m.answerQuestion(j)
	}

	j.finish(res, err, m.base.Err() != nil)
	if remember {
		m.remember(j)
	}
}

// Get returns a job by id, from memory or else the history.
func (m *Manager) Get(id string) (*Job, error) {
	m.mu.Lock()
	j, ok := m.jobs[id]
	m.mu.Unlock()
	switch {
	case ok:
		return j, nil
	case m.deps.History != nil:
		return m.deps.History.load(id)
	}
	return nil, ErrNotFound
}

// List returns ownerID's jobs ("" = all), newest first.
func (m *Manager) List(ownerID string) []*Job {
	m.mu.Lock()
	out := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		if ownerID == "" || j.OwnerID() == ownerID {
			out = append(out, j)
		}
	}
	m.mu.Unlock()
	sort.Slice(out, func(a, b int) bool { return out[a].Created.After(out[b].Created) })
	return out
}

// Confirm answers a pending confirmation for statement stmt (1-based).
func (m *Manager) Confirm(id string, stmt int, d pipeline.Decision) error {
	j, err := m.Get(id)
	if err != nil {
		return err
	}
	return j.confirm(stmt, d)
}

// Cancel stops a queued or running job. Canceling a finished job is a no-op.
func (m *Manager) Cancel(id string) error {
	j, err := m.Get(id)
	if err != nil {
		return err
	}
	j.requestCancel()
	return nil
}

// Image transcription limits.
const (
	MaxImages     = 4
	MaxImageBytes = 5 << 20 // decoded, per image
	// A key with a daily job cap may transcribe this many images per job.
	readsPerJob = 3
)

var reImageURL = regexp.MustCompile(`^data:image/(png|jpeg|webp|gif);base64,[A-Za-z0-9+/]+=*$`)

// ErrNoVision means the server reads no images.
var ErrNoVision = errors.New("this server does not read images")

// Transcribe reads images of a problem into text for owner (Markdown with
// LaTeX), for the client to review before submitting it as a job. It is
// charged like a job's LLM calls and, for keys with a daily job cap, limited
// to readsPerJob times that cap per day.
func (m *Manager) Transcribe(ctx context.Context, images []string, owner *auth.Principal) (string, error) {
	if owner == nil {
		owner = auth.Anonymous
	}
	model := m.cfg.VisionModel
	switch {
	case model == "":
		return "", ErrNoVision
	case !owner.ModelAllowed(model):
		return "", fmt.Errorf("%w: %q reads images on this server", ErrModelNotAllowed, model)
	case len(images) == 0 || len(images) > MaxImages:
		return "", fmt.Errorf("%w: send 1 to %d images", ErrInvalid, MaxImages)
	}
	for i, u := range images {
		if !reImageURL.MatchString(u) {
			return "", fmt.Errorf("%w: image %d must be a base64 data URL of a PNG, JPEG, WebP or GIF", ErrInvalid, i+1)
		}
		if b := (len(u) - strings.IndexByte(u, ',') - 1) / 4 * 3; b > MaxImageBytes {
			return "", fmt.Errorf("%w: image %d is %d bytes, limit is %d", ErrInvalid, i+1, b, MaxImageBytes)
		}
	}

	m.mu.Lock()
	m.rollDayLocked()
	if owner.DailyJobs > 0 && m.ownerReads[owner.QuotaID()] >= readsPerJob*owner.DailyJobs {
		m.mu.Unlock()
		return "", fmt.Errorf("%w (%d image readings per UTC day)", ErrDailyJobs, readsPerJob*owner.DailyJobs)
	}
	budget, err := m.budgetLocked(owner, m.cfg.DefaultBudgetUSD)
	if err != nil {
		m.mu.Unlock()
		return "", err
	}
	m.ownerReads[owner.QuotaID()]++
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	agent := llm.NewAgent(m.deps.Chatter, llm.Options{BudgetUSD: budget})
	text, err := agent.Transcribe(ctx, llm.ModelSpec{Model: model, Effort: llm.EffortNone, MaxTokens: 4096}, images)
	usd, _ := agent.Spent()
	m.charge(owner, usd)
	return text, err
}

// Usage is one principal's consumption, for GET /v1/status.
type Usage struct {
	SpentTodayUSD  float64  `json:"spent_today_usd"`
	DailyBudgetUSD float64  `json:"daily_budget_usd,omitempty"` // 0 = only server-wide caps
	RemainingUSD   *float64 `json:"remaining_usd,omitempty"`
	ActiveJobs     int      `json:"active_jobs"`
	MaxActiveJobs  int      `json:"max_active_jobs"`
	JobsToday      int      `json:"jobs_today"`
	DailyJobs      int      `json:"daily_jobs,omitempty"` // 0 = no cap
}

// OwnerUsage reports p's spending today and active jobs.
func (m *Manager) OwnerUsage(p *auth.Principal) Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDayLocked()
	u := Usage{
		SpentTodayUSD: m.ownerSpent[p.QuotaID()], DailyBudgetUSD: p.DailyBudgetUSD,
		ActiveJobs: m.ownerActive[p.QuotaID()], MaxActiveJobs: m.cfg.MaxActivePerKey,
		JobsToday: m.ownerJobs[p.QuotaID()], DailyJobs: p.DailyJobs,
	}
	if p.DailyBudgetUSD > 0 {
		left := max(p.DailyBudgetUSD-u.SpentTodayUSD, 0)
		u.RemainingUSD = &left
	}
	return u
}

// Stats is a snapshot for health endpoints.
type Stats struct {
	Active        int     `json:"active"` // queued + running
	Jobs          int     `json:"jobs"`   // kept in memory
	DailySpentUSD float64 `json:"daily_spent_usd"`
}

func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rollDayLocked()
	return Stats{Active: m.active, Jobs: len(m.jobs), DailySpentUSD: m.daySpent}
}

// Shutdown stops accepting jobs and waits for running ones until ctx is
// done; then it cancels the rest and waits for them to wind down.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()
	close(m.stop)

	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		m.baseCancel()
		<-done
		return ctx.Err()
	}
}

func (m *Manager) rollDayLocked() {
	if d := time.Now().UTC().Format("2006-01-02"); d != m.day {
		m.day, m.daySpent, m.ownerSpent, m.ownerJobs, m.ownerReads = d, 0, map[string]float64{}, map[string]int{}, map[string]int{}
	}
}

func (m *Manager) janitor() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			m.prune(time.Now())
		case <-m.stop:
			return
		}
	}
}

// prune drops finished jobs past Retention, then the oldest finished ones
// beyond MaxJobs.
func (m *Manager) prune(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type fin struct {
		id string
		at time.Time
	}
	var done []fin
	for id, j := range m.jobs {
		j.mu.Lock()
		terminal, at := j.state.Terminal() && !j.chatActiveLocked(), j.finished
		if j.chatAt.After(at) {
			at = j.chatAt
		}
		j.mu.Unlock()
		if _, ok := m.jobs[j.Parent]; ok {
			continue // kept as long as its chat
		}
		if !terminal {
			continue
		}
		if now.Sub(at) > m.cfg.Retention {
			delete(m.jobs, id)
			continue
		}
		done = append(done, fin{id, at})
	}
	if over := len(m.jobs) - m.cfg.MaxJobs; over > 0 {
		sort.Slice(done, func(a, b int) bool { return done[a].at.Before(done[b].at) })
		for _, f := range done[:min(over, len(done))] {
			delete(m.jobs, f.id)
		}
	}
}

var idEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

func newID() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return idEnc.EncodeToString(b) // 16 chars, unguessable
}
