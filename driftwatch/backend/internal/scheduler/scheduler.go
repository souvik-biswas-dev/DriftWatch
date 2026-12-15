// Package scheduler runs the drift-detection loop. Every registered project
// gets its own goroutine that wakes on a ticker (default 60s) and whenever an
// agent push or a git webhook triggers it; triggers are coalesced, and scans of
// one project never overlap.
package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/souvik-biswas-dev/driftwatch/internal/cache"
	"github.com/souvik-biswas-dev/driftwatch/internal/crypto"
	"github.com/souvik-biswas-dev/driftwatch/internal/diff"
	"github.com/souvik-biswas-dev/driftwatch/internal/discord"
	"github.com/souvik-biswas-dev/driftwatch/internal/ghclient"
	"github.com/souvik-biswas-dev/driftwatch/internal/mailer"
	"github.com/souvik-biswas-dev/driftwatch/internal/model"
	"github.com/souvik-biswas-dev/driftwatch/internal/store"
)

const (
	liveTTL     = 24 * time.Hour
	hashTTL     = 10 * time.Minute // bounds how long an unchanged state skips a full reconcile
	aiTTL       = 7 * 24 * time.Hour
	scanTimeout = 90 * time.Second
	touchEvery  = 30 * time.Second
)

func liveKey(id string) string    { return "driftwatch:live:" + id }
func hashKey(id string) string    { return "driftwatch:hash:v3:" + id }
func aiKey(id, fp string) string  { return "driftwatch:ai:" + id + ":" + fp }
func offlineKey(id string) string { return "driftwatch:offline:" + id }

// Analyzer is the optional LLM.
type Analyzer interface {
	Enabled() bool
	Analyze(ctx context.Context, drifts []model.Drift) (*model.Analysis, error)
}

// Mailer sends email (implemented by *mailer.Client; faked in tests).
type Mailer interface {
	Enabled() bool
	Send(ctx context.Context, m mailer.Message) error
}

// Deps are the scheduler's collaborators.
type Deps struct {
	Store           *store.Store
	Cache           cache.Cache
	Box             *crypto.Box
	GitHub          *ghclient.Client
	AI              Analyzer
	Discord         *discord.Client
	Interval        time.Duration
	AgentStaleAfter time.Duration

	// Email alerts (all optional; Mail == nil or !Enabled() turns them off).
	Mail                    Mailer
	DashboardURL            string
	EmailMinSeverity        string // lowest severity that triggers an email (default "warning")
	EmailDailyLimit         int    // across all projects (default 200)
	EmailProjectHourlyLimit int    // per project (default 6)
}

// Scheduler owns one worker per project.
type Scheduler struct {
	d Deps

	mu      sync.Mutex
	workers map[string]*worker
	started bool
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	memMu sync.Mutex
	mem   map[string]liveEntry // fallback when Redis is unavailable
	touch map[string]time.Time

	bootAt     time.Time
	ownerEmail func(ctx context.Context, p *model.Project) (email string) // overridable in tests
}

type worker struct {
	id      string
	trigger chan struct{}
	force   atomic.Bool
	cancel  context.CancelFunc
}

type liveEntry struct {
	ReceivedAt time.Time          `json:"received_at"`
	Snapshot   model.LiveSnapshot `json:"snapshot"`
}

// New creates a stopped scheduler.
func New(d Deps) *Scheduler {
	if d.Interval <= 0 {
		d.Interval = 60 * time.Second
	}
	if d.AgentStaleAfter <= 0 {
		d.AgentStaleAfter = 3 * time.Minute
	}
	if d.EmailMinSeverity == "" {
		d.EmailMinSeverity = model.SevWarning
	}
	if d.EmailDailyLimit <= 0 {
		d.EmailDailyLimit = 200
	}
	if d.EmailProjectHourlyLimit <= 0 {
		d.EmailProjectHourlyLimit = 6
	}
	s := &Scheduler{d: d, workers: map[string]*worker{}, mem: map[string]liveEntry{}, touch: map[string]time.Time{}, bootAt: time.Now()}
	s.ownerEmail = s.lookupOwnerEmail
	return s
}

// Start launches workers for every registered project and any added later.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.started = true
	for _, w := range s.workers {
		s.launch(w)
	}
	slog.Info("scheduler started", "projects", len(s.workers), "interval", s.d.Interval.String())
}

// Stop cancels every worker and waits (up to ctx) for in-flight scans.
func (s *Scheduler) Stop(ctx context.Context) {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		slog.Info("scheduler stopped")
	case <-ctx.Done():
		slog.Warn("scheduler stop timed out; in-flight scans abandoned")
	}
}

// LoadAll registers every persisted project.
func (s *Scheduler) LoadAll(ctx context.Context) error {
	ps, err := s.d.Store.ListAllProjects(ctx)
	if err != nil {
		return err
	}
	for i := range ps {
		s.Register(ps[i].ID)
	}
	slog.Info("scheduler: projects loaded", "count", len(ps))
	return nil
}

// Register ensures a worker exists for the project (idempotent).
func (s *Scheduler) Register(projectID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workers[projectID]; ok {
		return
	}
	w := &worker{id: projectID, trigger: make(chan struct{}, 1)}
	s.workers[projectID] = w
	if s.started {
		s.launch(w)
	}
}

// Unregister stops a project's worker and forgets its cached state.
func (s *Scheduler) Unregister(projectID string) {
	s.mu.Lock()
	w := s.workers[projectID]
	delete(s.workers, projectID)
	s.mu.Unlock()
	if w != nil && w.cancel != nil {
		w.cancel()
	}
	s.memMu.Lock()
	delete(s.mem, projectID)
	delete(s.touch, projectID)
	s.memMu.Unlock()
	_ = s.d.Cache.Delete(context.Background(), liveKey(projectID))
	_ = s.d.Cache.Delete(context.Background(), hashKey(projectID))
}

// Trigger asks a project's worker to scan soon. force bypasses the unchanged-
// state shortcut and the GitHub conditional-request cache (used by webhooks).
// Returns false if the project is not registered.
func (s *Scheduler) Trigger(projectID string, force bool) bool {
	s.mu.Lock()
	w := s.workers[projectID]
	s.mu.Unlock()
	if w == nil {
		return false
	}
	if force {
		w.force.Store(true)
	}
	select {
	case w.trigger <- struct{}{}:
	default: // a scan is already queued; it will see the flag
	}
	return true
}

// Ingest stores the live state an agent pushed and triggers a scan. It is fast:
// the scan itself runs on the project's worker.
func (s *Scheduler) Ingest(ctx context.Context, projectID string, snap model.LiveSnapshot) error {
	s.Register(projectID)
	entry := liveEntry{ReceivedAt: time.Now().UTC(), Snapshot: snap}

	s.memMu.Lock()
	s.mem[projectID] = entry
	touch := time.Since(s.touch[projectID]) > touchEvery
	if touch {
		s.touch[projectID] = time.Now()
	}
	s.memMu.Unlock()

	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	// Live env values are raw (needed for comparison); keep them encrypted at
	// rest in the shared cache when an encryption key is configured.
	enc, err := s.d.Box.Encrypt(string(raw))
	if err != nil {
		return err
	}
	if err := s.d.Cache.Set(ctx, liveKey(projectID), enc, liveTTL); err != nil {
		slog.Warn("cache live state failed; using in-memory copy", "project_id", projectID, "error", err)
	}
	if touch {
		if err := s.d.Store.TouchAgentSeen(ctx, projectID); err != nil {
			slog.Warn("touch agent seen", "project_id", projectID, "error", err)
		}
	}
	s.Trigger(projectID, false)
	return nil
}

func (s *Scheduler) launch(w *worker) {
	ctx, cancel := context.WithCancel(s.ctx)
	w.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.loop(ctx, w)
	}()
}

func (s *Scheduler) loop(ctx context.Context, w *worker) {
	// Stagger first scans so a restart doesn't hit GitHub with every project at once.
	first := time.NewTimer(2*time.Second + time.Duration(rand.Int63n(int64(5*time.Second))))
	defer first.Stop()
	tick := time.NewTicker(s.d.Interval)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		case <-tick.C:
		case <-w.trigger:
		}
		force := w.force.Swap(false)
		sctx, cancel := context.WithTimeout(ctx, scanTimeout)
		if err := s.scan(sctx, w.id, force); err != nil && ctx.Err() == nil {
			slog.Error("scan failed", "project_id", w.id, "error", err)
		}
		cancel()
	}
}

// loadLive returns the newest live state: shared cache first, then memory.
func (s *Scheduler) loadLive(ctx context.Context, id string) (liveEntry, bool) {
	if raw, ok, err := s.d.Cache.Get(ctx, liveKey(id)); err == nil && ok {
		if plain, derr := s.d.Box.Decrypt(raw); derr == nil {
			var e liveEntry
			if json.Unmarshal([]byte(plain), &e) == nil {
				return e, true
			}
		}
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	e, ok := s.mem[id]
	return e, ok
}

// scan is one pass for one project.
func (s *Scheduler) scan(ctx context.Context, id string, force bool) error {
	p, err := s.d.Store.ProjectByID(ctx, id)
	if err != nil {
		return fmt.Errorf("load project: %w", err)
	}
	if p == nil { // deleted
		s.Unregister(id)
		return nil
	}
	log := slog.With("project_id", p.ID, "project", p.Name)

	entry, ok := s.loadLive(ctx, id)
	if !ok {
		log.Debug("no agent state yet; skipping scan")
		return nil
	}
	if age := time.Since(entry.ReceivedAt); age > s.d.AgentStaleAfter {
		log.Debug("agent state is stale; skipping scan", "age", age.Round(time.Second).String())
		s.maybeAlertOffline(ctx, p, age, log)
		return nil
	}
	s.clearOffline(ctx, id) // the agent is reporting again; re-arm the offline alert

	token := s.githubToken(ctx, p, log)
	declared, staleErr, err := s.d.GitHub.FetchDeclared(ctx, p.RepoOwner, p.RepoName, p.RepoBranch, p.ComposePath, token, force)
	if err != nil {
		return fmt.Errorf("fetch declared config: %w", err)
	}
	if staleErr != nil {
		log.Warn("using stale declared config", "error", staleErr)
	}

	live := entry.Snapshot.Containers
	stateHash := model.StateHash(live, declared.Services)

	if !force {
		if prev, found, err := s.d.Cache.Get(ctx, hashKey(id)); err == nil && found && prev == stateHash {
			log.Debug("live and declared state unchanged; skipping")
			_ = s.d.Store.TouchScanned(ctx, id)
			return nil
		}
	}

	drifts := diff.Compute(live, declared.Services)

	liveJSON, _ := json.Marshal(diff.RedactStates(live))
	declJSON, _ := json.Marshal(diff.RedactStates(declared.Services))
	snapID, err := s.d.Store.CreateSnapshot(ctx, id, stateHash, liveJSON, declJSON)
	if err != nil {
		return fmt.Errorf("create snapshot: %w", err)
	}
	res, err := s.d.Store.Reconcile(ctx, id, snapID, drifts)
	if err != nil {
		return fmt.Errorf("reconcile: %w", err)
	}
	log.Info("scan complete", "drifts", len(drifts), "new", len(res.Created),
		"auto_resolved", res.AutoResolved, "updated", res.Updated, "open", len(res.Open))

	if err := s.analyzeAndAlert(ctx, p, res, log); err != nil {
		log.Error("analysis/alert failed", "error", err) // drifts are already saved
	}

	// Remember the hash only after everything above succeeded, so a failed scan
	// is retried on the next tick instead of being skipped.
	if err := s.d.Cache.Set(ctx, hashKey(id), stateHash, hashTTL); err != nil {
		log.Warn("cache state hash", "error", err)
	}
	_ = s.d.Store.TouchScanned(ctx, id)
	return nil
}

// analyzeAndAlert fills in summaries/fix commands and alerts about NEW drifts.
func (s *Scheduler) analyzeAndAlert(ctx context.Context, p *model.Project, res *store.ReconcileResult, log *slog.Logger) error {
	if len(res.Open) == 0 {
		return nil
	}
	needs := len(res.Created) > 0
	for _, e := range res.Open {
		if e.FixCommand == nil {
			needs = true
		}
	}
	if !needs {
		return nil
	}

	open := make([]model.Drift, len(res.Open))
	for i, e := range res.Open {
		open[i] = e.AsDrift()
	}
	analysis := s.analysis(ctx, p.ID, open, log)

	for _, e := range res.Open {
		if e.FixCommand != nil && e.AISummary != nil {
			continue
		}
		var summary *string
		if analysis.AI {
			sm := analysis.Summary
			summary = &sm
		}
		if err := s.d.Store.SetAnalysis(ctx, e.ID, summary, analysis.FixFor(e.AsDrift())); err != nil {
			log.Error("store analysis", "event_id", e.ID, "error", err)
		}
	}

	if len(res.Created) == 0 {
		return nil
	}
	fresh := make([]model.Drift, len(res.Created))
	ids := make([]string, len(res.Created))
	for i, e := range res.Created {
		fresh[i], ids[i] = e.AsDrift(), e.ID
	}
	if p.DiscordWebhookURL == "" {
		log.Debug("no discord webhook configured")
	}
	discordErr := s.d.Discord.SendDriftAlert(ctx, p.DiscordWebhookURL, p.Name, analysis, fresh, len(res.Open))
	discordSent := discordErr == nil && p.DiscordWebhookURL != ""
	// Email is independent of Discord: one channel failing must not block the other.
	emailSent := s.emailDriftAlert(ctx, p, analysis, fresh, len(res.Open), log)

	if discordSent || emailSent {
		if err := s.d.Store.MarkAlerted(ctx, ids); err != nil {
			log.Error("mark alerted", "error", err)
		}
	}
	if discordErr != nil {
		return fmt.Errorf("discord alert: %w", discordErr)
	}
	return nil
}

// analysis returns an Analysis for a drift set, calling the LLM only when this
// exact set has never been analyzed: results are cached in Redis under the
// SHA-256 fingerprint of the drifts. Falls back to rule-based analysis.
func (s *Scheduler) analysis(ctx context.Context, projectID string, drifts []model.Drift, log *slog.Logger) *model.Analysis {
	if s.d.AI == nil || !s.d.AI.Enabled() {
		return diff.RuleBased(drifts)
	}
	key := aiKey(projectID, model.Fingerprint(drifts))
	if raw, ok, err := s.d.Cache.Get(ctx, key); err == nil && ok {
		var a model.Analysis
		if json.Unmarshal([]byte(raw), &a) == nil && a.Summary != "" {
			log.Debug("analysis served from cache (no LLM call)")
			return &a
		}
	}
	a, err := s.d.AI.Analyze(ctx, drifts)
	if err != nil {
		log.Warn("LLM analysis failed; using rule-based analysis", "error", err)
		return diff.RuleBased(drifts)
	}
	if b, err := json.Marshal(a); err == nil {
		_ = s.d.Cache.Set(ctx, key, string(b), aiTTL)
	}
	return a
}

// githubToken: project token, else the owner's OAuth token, else "" (public repos).
func (s *Scheduler) githubToken(ctx context.Context, p *model.Project, log *slog.Logger) string {
	if p.GithubTokenEnc != nil && *p.GithubTokenEnc != "" {
		if t, err := s.d.Box.Decrypt(*p.GithubTokenEnc); err == nil {
			return t
		} else {
			log.Error("decrypt project github token", "error", err)
		}
	}
	if p.UserID != nil {
		enc, err := s.d.Store.UserGithubToken(ctx, *p.UserID)
		if err == nil && enc != "" {
			if t, derr := s.d.Box.Decrypt(enc); derr == nil {
				return t
			} else {
				log.Error("decrypt owner oauth token", "error", derr)
			}
		}
	}
	return ""
}

// ---- email alerts ---------------------------------------------------------------

func (s *Scheduler) emailEnabled(p *model.Project) bool {
	return s.d.Mail != nil && s.d.Mail.Enabled() && p.EmailAlerts
}

func (s *Scheduler) lookupOwnerEmail(ctx context.Context, p *model.Project) string {
	if p.UserID == nil {
		return ""
	}
	prof, err := s.d.Store.UserProfile(ctx, *p.UserID)
	if err != nil || prof == nil {
		return ""
	}
	return prof.Email
}

// emailDriftAlert emails the project owner about NEW drifts at or above the
// configured severity. It returns true only if an email was actually sent.
func (s *Scheduler) emailDriftAlert(ctx context.Context, p *model.Project, a *model.Analysis, fresh []model.Drift, totalOpen int, log *slog.Logger) bool {
	if !s.emailEnabled(p) {
		return false
	}
	min := model.SeverityRank(s.d.EmailMinSeverity)
	var worthy []model.Drift
	for _, d := range fresh {
		if model.SeverityRank(d.Severity) >= min {
			worthy = append(worthy, d)
		}
	}
	if len(worthy) == 0 {
		return false
	}
	to := s.ownerEmail(ctx, p)
	if to == "" {
		log.Warn("email alerts are on but the project owner has no email address on file")
		return false
	}
	if !s.allowEmail(ctx, p.ID, log) {
		return false
	}
	msg := mailer.DriftAlert(mailer.AlertData{
		Project: p.Name, DashboardURL: s.projectURL(p.ID), Analysis: a, Fresh: worthy, TotalOpen: totalOpen,
	})
	msg.To = to
	if err := s.d.Mail.Send(ctx, msg); err != nil {
		log.Error("email alert failed", "error", err)
		return false
	}
	log.Info("email alert sent", "drifts", len(worthy))
	return true
}

// shouldAlertOffline decides whether an "agent offline" email is due. A grace
// period after boot avoids a false alarm when the backend itself was down and
// agents have not had time to reconnect yet.
func shouldAlertOffline(sinceBoot, staleAfter time.Duration, alreadyAlerted bool) bool {
	return !alreadyAlerted && sinceBoot > staleAfter
}

func (s *Scheduler) maybeAlertOffline(ctx context.Context, p *model.Project, silent time.Duration, log *slog.Logger) {
	if !s.emailEnabled(p) {
		return
	}
	_, already, err := s.d.Cache.Get(ctx, offlineKey(p.ID))
	if err != nil {
		return
	}
	if !shouldAlertOffline(time.Since(s.bootAt), s.d.AgentStaleAfter, already) {
		return
	}
	// One attempt per outage, whether or not the send succeeds.
	_ = s.d.Cache.Set(ctx, offlineKey(p.ID), "1", 7*24*time.Hour)

	to := s.ownerEmail(ctx, p)
	if to == "" || !s.allowEmail(ctx, p.ID, log) {
		return
	}
	msg := mailer.AgentOffline(p.Name, s.projectURL(p.ID), silent)
	msg.To = to
	if err := s.d.Mail.Send(ctx, msg); err != nil {
		log.Error("agent-offline email failed", "error", err)
		return
	}
	log.Info("agent-offline email sent", "silent_for", silent.Round(time.Second).String())
}

func (s *Scheduler) clearOffline(ctx context.Context, id string) {
	_ = s.d.Cache.Delete(ctx, offlineKey(id))
}

func (s *Scheduler) projectURL(id string) string {
	if s.d.DashboardURL == "" {
		return ""
	}
	return strings.TrimRight(s.d.DashboardURL, "/") + "/dashboard/" + id
}

// allowEmail enforces two budgets so a flapping container can't burn the free
// Brevo quota: a per-project hourly cap and a global daily cap. Counters live
// in the cache (approximate under concurrency, which is fine for a safety valve).
func (s *Scheduler) allowEmail(ctx context.Context, projectID string, log *slog.Logger) bool {
	now := time.Now().UTC()
	dayKey := "driftwatch:mail:day:" + now.Format("20060102")
	hourKey := "driftwatch:mail:p:" + projectID + ":" + now.Format("2006010215")

	day, hour := s.counter(ctx, dayKey), s.counter(ctx, hourKey)
	if day >= s.d.EmailDailyLimit {
		log.Warn("daily email limit reached; skipping email", "limit", s.d.EmailDailyLimit)
		return false
	}
	if hour >= s.d.EmailProjectHourlyLimit {
		log.Warn("hourly email limit reached for this project; skipping email", "limit", s.d.EmailProjectHourlyLimit)
		return false
	}
	_ = s.d.Cache.Set(ctx, dayKey, strconv.Itoa(day+1), 26*time.Hour)
	_ = s.d.Cache.Set(ctx, hourKey, strconv.Itoa(hour+1), 2*time.Hour)
	return true
}

func (s *Scheduler) counter(ctx context.Context, key string) int {
	v, ok, err := s.d.Cache.Get(ctx, key)
	if err != nil || !ok {
		return 0
	}
	n, _ := strconv.Atoi(v)
	return n
}
