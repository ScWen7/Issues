package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ScWen7/AgentPlatform/internal/runtime"
)

const defaultLease = time.Minute

type HubOptions struct {
	LeaseTimeout  time.Duration
	SweepInterval time.Duration
	CancelGrace   time.Duration
	stickyTTL     time.Duration
}

type registeredRunner struct {
	RunnerSummary
	queue []Call
	wake  chan struct{}
}

func (r *registeredRunner) notify() {
	close(r.wake)
	r.wake = make(chan struct{})
}

type delivery struct {
	result ResultRequest
	err    error
}

type pendingCall struct {
	runner  *registeredRunner
	onEvent runtime.StreamSink
	done    chan delivery
}

type stickyRunner struct {
	id       string
	lastUsed time.Time
}

type Hub struct {
	mu      sync.Mutex
	runners map[string]*registeredRunner
	pending map[string]*pendingCall
	sticky  map[string]stickyRunner
	options HubOptions
	stop    chan struct{}
	stopped chan struct{}
}

func NewHub(options ...HubOptions) *Hub {
	var o HubOptions
	if len(options) > 0 {
		o = options[0]
	}
	if o.LeaseTimeout <= 0 {
		o.LeaseTimeout = defaultLease
	}
	if o.SweepInterval <= 0 {
		o.SweepInterval = min(5*time.Second, max(o.LeaseTimeout/2, time.Millisecond))
	}
	if o.CancelGrace <= 0 {
		o.CancelGrace = 3 * time.Second
	}
	if o.stickyTTL <= 0 {
		o.stickyTTL = 2 * time.Hour
	}
	h := &Hub{
		runners: make(map[string]*registeredRunner), pending: make(map[string]*pendingCall),
		sticky: make(map[string]stickyRunner), options: o,
		stop: make(chan struct{}), stopped: make(chan struct{}),
	}
	go h.watchLeases()
	return h
}

func (h *Hub) Close() {
	h.mu.Lock()
	select {
	case <-h.stop:
	default:
		close(h.stop)
		for _, r := range h.runners {
			h.dropLocked(r)
		}
	}
	h.mu.Unlock()
	<-h.stopped
}

func (h *Hub) watchLeases() {
	defer close(h.stopped)
	t := time.NewTicker(h.options.SweepInterval)
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case now := <-t.C:
			h.mu.Lock()
			for _, r := range h.runners {
				if r.Online && now.Sub(r.LastSeen) >= h.options.LeaseTimeout {
					h.dropLocked(r)
				}
			}
			maps.DeleteFunc(h.sticky, func(_ string, entry stickyRunner) bool {
				return now.Sub(entry.lastUsed) >= h.options.stickyTTL
			})
			h.mu.Unlock()
		}
	}
}

func (h *Hub) dropLocked(r *registeredRunner) {
	r.Online = false
	r.queue = nil
	r.notify()
	for id, call := range h.pending {
		if call.runner == r {
			h.finishLocked(id, call, delivery{err: ErrRunnerLost})
		}
	}
}

func (h *Hub) finishLocked(id string, p *pendingCall, d delivery) {
	delete(h.pending, id)
	p.runner.ActiveCalls--
	p.done <- d
}

// Invoke sends one typed request. Even a canceled or failed execution can return a partial reply.
func (h *Hub) Invoke(ctx context.Context, runnerID string, kind CallKind, request, reply any, onEvent runtime.StreamSink) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !kind.invocable() {
		return fmt.Errorf("unsupported runner call %q", kind)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return err
	}
	id := rand.Text()
	h.mu.Lock()
	r := h.runners[runnerID]
	if r == nil || !r.Online {
		h.mu.Unlock()
		return ErrRunnerOffline
	}
	p := &pendingCall{runner: r, onEvent: onEvent, done: make(chan delivery, 1)}
	h.pending[id] = p
	r.ActiveCalls++
	call := Call{ID: id, Kind: kind, Payload: raw}
	call.Deadline, _ = ctx.Deadline()
	r.queue = append(r.queue, call)
	r.notify()
	h.mu.Unlock()

	var d delivery
	select {
	case d = <-p.done:
	case <-ctx.Done():
		h.mu.Lock()
		if h.pending[id] != nil {
			// Do not start queued work after its caller has gone away.
			r.queue = slices.DeleteFunc(r.queue, func(c Call) bool { return c.ID == id })
			cancel, _ := json.Marshal(cancelRequest{CallID: id})
			r.queue = append(r.queue, Call{ID: rand.Text(), Kind: CallCancel, Payload: cancel})
			r.notify()
		}
		h.mu.Unlock()
		timer := time.NewTimer(h.options.CancelGrace)
		defer timer.Stop()
		select {
		case d = <-p.done:
		case <-timer.C:
			h.mu.Lock()
			if h.pending[id] != nil {
				h.finishLocked(id, p, delivery{err: ctx.Err()})
			}
			h.mu.Unlock()
			d = <-p.done
		}
	}
	if reply != nil && len(d.result.Payload) > 0 {
		if err := json.Unmarshal(d.result.Payload, reply); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if d.err != nil {
		return d.err
	}
	if d.result.Canceled {
		return context.Canceled
	}
	if d.result.Error != "" {
		return errors.New(d.result.Error)
	}
	return nil
}

func (h *Hub) ExecuteRemote(ctx context.Context, runnerID string, req runtime.ExecuteRequest) (runtime.ExecuteResult, error) {
	var result runtime.ExecuteResult
	err := h.Invoke(ctx, runnerID, CallExecute, req, &result, req.OnEvent)
	return result, err
}

func (h *Hub) HTTPHandler(authFn func(*http.Request) (string, bool)) http.Handler {
	if authFn == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		})
	}
	mux := http.NewServeMux()
	type endpoint func(http.ResponseWriter, *http.Request, string)
	register := func(pattern string, serve endpoint) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			member, ok := authFn(r)
			if !ok || member == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			serve(w, r, member)
		})
	}
	register("POST /api/runner/hello", h.hello)
	register("GET /api/runner/poll", h.poll)
	register("POST /api/runner/calls/{id}/events", h.events)
	register("POST /api/runner/calls/{id}/result", h.result)
	return mux
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

func (h *Hub) hello(w http.ResponseWriter, req *http.Request, member string) {
	var hello HelloRequest
	if !readJSON(w, req, &hello) {
		return
	}
	if hello.Version != ProtocolVersion {
		http.Error(w, ErrVersionMismatch.Error(), http.StatusUpgradeRequired)
		return
	}
	if strings.TrimSpace(hello.RunnerID) == "" {
		http.Error(w, "runnerId required", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	select {
	case <-h.stop:
		h.mu.Unlock()
		http.Error(w, "hub closed", http.StatusServiceUnavailable)
		return
	default:
	}
	if old := h.runners[hello.RunnerID]; old != nil {
		if old.MemberID != member {
			h.mu.Unlock()
			http.Error(w, "runner belongs to another member", http.StatusForbidden)
			return
		}
		h.dropLocked(old)
	}
	r := &registeredRunner{wake: make(chan struct{})}
	h.runners[hello.RunnerID] = r
	r.RunnerSummary = RunnerSummary{
		RunnerID: hello.RunnerID, MemberID: member, Hostname: hello.Hostname,
		Providers: hello.Providers, ProviderDetails: cloneProviderHealths(hello.ProviderDetails),
		Repos: hello.Repos, ShareNoCode: hello.ShareNoCode,
		Online: true, LastSeen: time.Now(),
	}
	h.mu.Unlock()
	writeJSON(w, HelloResponse{OK: true, RunnerID: hello.RunnerID, MemberID: member, LeaseMS: max(1, h.options.LeaseTimeout.Milliseconds())})
}

func (h *Hub) poll(w http.ResponseWriter, req *http.Request, member string) {
	query := req.URL.Query()
	wait := 25 * time.Second
	if value := query.Get("wait"); value != "" {
		duration, err := time.ParseDuration(value)
		if err != nil {
			seconds, e := strconv.ParseUint(value, 10, 32)
			if e != nil {
				http.Error(w, "invalid wait", http.StatusBadRequest)
				return
			}
			duration = time.Duration(seconds) * time.Second
		}
		wait = max(0, min(30*time.Second, duration))
	}
	// Leave time for the next poll to renew even when a short lease is configured.
	timer := time.NewTimer(min(wait, h.options.LeaseTimeout/2))
	defer timer.Stop()
	id := query.Get("runnerId")
	var r *registeredRunner
	timedOut := false
	for req.Context().Err() == nil {
		h.mu.Lock()
		if r == nil {
			r = h.runners[id]
		}
		switch {
		case r != nil && r.MemberID != member:
			h.mu.Unlock()
			http.Error(w, "runner belongs to another member", http.StatusForbidden)
			return
		case r != nil && r != h.runners[id]:
			h.mu.Unlock()
			http.Error(w, "runner session replaced", http.StatusGone)
			return
		case r == nil || !r.Online:
			h.mu.Unlock()
			http.Error(w, "hello required", http.StatusConflict)
			return
		}
		r.LastSeen = time.Now()
		if len(r.queue) > 0 {
			calls := r.queue
			r.queue = nil
			h.mu.Unlock()
			if err := writeJSON(w, PollResponse{Calls: calls}); err != nil {
				h.mu.Lock()
				for _, call := range calls {
					if pending := h.pending[call.ID]; pending != nil {
						h.finishLocked(call.ID, pending, delivery{err: fmt.Errorf("deliver runner call: %w", err)})
					}
				}
				h.mu.Unlock()
			}
			return
		}
		if timedOut {
			h.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		wake := r.wake
		h.mu.Unlock()
		select {
		case <-req.Context().Done():
			return
		case <-timer.C:
			timedOut = true
		case <-wake:
		}
	}
}

// Called with mu held. A callback can only consume the runner's own outstanding call.
func (h *Hub) callbackLocked(w http.ResponseWriter, r *http.Request, member string) *pendingCall {
	p := h.pending[r.PathValue("id")]
	if p == nil {
		http.Error(w, ErrCallReplaced.Error(), http.StatusGone)
		return nil
	}
	if p.runner.MemberID != member || p.runner.RunnerID != r.Header.Get("X-Runner-ID") {
		http.Error(w, "wrong runner", http.StatusForbidden)
		return nil
	}
	return p
}

func (h *Hub) readCallback(w http.ResponseWriter, r *http.Request, member string, body any) bool {
	h.mu.Lock()
	p := h.callbackLocked(w, r, member)
	h.mu.Unlock()
	// Reject stale IDs before reading their bodies. The handlers recheck the
	// call under the lock because it can finish while the body is arriving.
	return p != nil && readJSON(w, r, body)
}

func (h *Hub) events(w http.ResponseWriter, r *http.Request, member string) {
	var body EventsRequest
	if !h.readCallback(w, r, member, &body) {
		return
	}
	h.mu.Lock()
	p := h.callbackLocked(w, r, member)
	if p != nil {
		p.runner.LastSeen = time.Now()
	}
	h.mu.Unlock()
	if p == nil {
		return
	}
	if p.onEvent != nil {
		for _, event := range body.Events {
			p.onEvent(event)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Hub) result(w http.ResponseWriter, r *http.Request, member string) {
	var body ResultRequest
	if !h.readCallback(w, r, member, &body) {
		return
	}
	h.mu.Lock()
	p := h.callbackLocked(w, r, member)
	if p != nil {
		p.runner.LastSeen = time.Now()
		h.finishLocked(r.PathValue("id"), p, delivery{result: body})
	}
	h.mu.Unlock()
	if p != nil {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Hub) ListOnlineRunners() []RunnerSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]RunnerSummary, 0, len(h.runners))
	for _, r := range h.runners {
		if r.Online {
			s := r.RunnerSummary
			s.Providers = slices.Clone(s.Providers)
			s.ProviderDetails = cloneProviderHealths(s.ProviderDetails)
			s.Repos = maps.Clone(s.Repos)
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b RunnerSummary) int { return cmp.Compare(a.RunnerID, b.RunnerID) })
	return out
}

// RunnerMemberID returns the authenticated member ID owning runnerID, or empty string if unknown.
func (h *Hub) RunnerMemberID(runnerID string) string {
	if runnerID == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.runners[runnerID]; r != nil {
		return r.MemberID
	}
	return ""
}

// ProbeRunnerProviders triggers a fresh CLI scan on a specific online runner and caches the catalog.
func (h *Hub) ProbeRunnerProviders(ctx context.Context, runnerID string) ([]runtime.ProviderHealth, error) {
	var details []runtime.ProviderHealth
	if err := h.Invoke(ctx, runnerID, CallProbeProviders, nil, &details, nil); err != nil {
		return nil, err
	}
	cloned := cloneProviderHealths(details)
	names := make([]string, 0, len(cloned))
	for _, p := range cloned {
		if p.Executable && p.Available && p.Provider != "" {
			names = append(names, p.Provider)
		}
	}
	h.mu.Lock()
	if r := h.runners[runnerID]; r != nil && r.Online {
		r.ProviderDetails = cloneProviderHealths(cloned)
		r.Providers = names
	}
	h.mu.Unlock()
	return cloned, nil
}

// ProvidersForMember merges scanned CLI capabilities across all online runners belonging to memberID.
func (h *Hub) ProvidersForMember(memberID string) ([]runtime.ProviderHealth, []string, bool) {
	if memberID == "" {
		return nil, nil, false
	}
	runners := h.ListOnlineRunners()
	var mine []RunnerSummary
	for _, r := range runners {
		if r.MemberID == memberID {
			mine = append(mine, r)
		}
	}
	if len(mine) == 0 {
		return nil, nil, false
	}
	var hostnames []string
	seenHosts := make(map[string]bool)
	var merged []runtime.ProviderHealth
	byProvider := make(map[string]int)

	addEntry := func(entry runtime.ProviderHealth) {
		idx, exists := byProvider[entry.Provider]
		if !exists {
			byProvider[entry.Provider] = len(merged)
			merged = append(merged, entry)
			return
		}
		cur := merged[idx]
		curModels := cur.Models
		modelIdx := make(map[string]int, len(curModels))
		for i, m := range curModels {
			modelIdx[m.ID] = i
		}
		if !cur.Available && entry.Available {
			cur = entry
		} else {
			if cur.BinaryPath == "" {
				cur.BinaryPath = entry.BinaryPath
			}
			if cur.Version == "" {
				cur.Version = entry.Version
			}
			if cur.DefaultModel == "" {
				cur.DefaultModel = entry.DefaultModel
			}
		}
		mergedModels := slices.Clone(curModels)
		for _, m := range entry.Models {
			if existingIdx, ok := modelIdx[m.ID]; ok {
				if mergedModels[existingIdx].Thinking == nil && m.Thinking != nil {
					mergedModels[existingIdx] = m
				}
				continue
			}
			modelIdx[m.ID] = len(mergedModels)
			mergedModels = append(mergedModels, m)
		}
		cur.Models = mergedModels
		merged[idx] = cur
	}

	for _, r := range mine {
		if r.Hostname != "" && !seenHosts[r.Hostname] {
			seenHosts[r.Hostname] = true
			hostnames = append(hostnames, r.Hostname)
		}
		if len(r.ProviderDetails) > 0 {
			for _, p := range cloneProviderHealths(r.ProviderDetails) {
				if p.Provider != "" {
					addEntry(p)
				}
			}
			continue
		}
		for _, prov := range r.Providers {
			if prov == "" {
				continue
			}
			addEntry(runtime.ProviderHealth{
				Provider:   prov,
				Label:      prov,
				Binary:     prov,
				Available:  true,
				Executable: true,
			})
		}
	}
	return merged, hostnames, true
}

// RefreshProvidersForMember probes every online runner owned by memberID with a bounded timeout and returns the merged catalog.
func (h *Hub) RefreshProvidersForMember(ctx context.Context, memberID string) ([]runtime.ProviderHealth, []string, bool) {
	if memberID == "" {
		return nil, nil, false
	}
	h.mu.Lock()
	var ids []string
	for _, r := range h.runners {
		if r.Online && r.MemberID == memberID {
			ids = append(ids, r.RunnerID)
		}
	}
	h.mu.Unlock()
	if len(ids) == 0 {
		return nil, nil, false
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			_, _ = h.ProbeRunnerProviders(probeCtx, id)
		})
	}
	wg.Wait()
	return h.ProvidersForMember(memberID)
}

func cloneProviderHealths(in []runtime.ProviderHealth) []runtime.ProviderHealth {
	if in == nil {
		return nil
	}
	out := make([]runtime.ProviderHealth, len(in))
	for i, p := range in {
		out[i] = p
		if p.Models != nil {
			models := make([]runtime.ProviderModelOption, len(p.Models))
			for j, m := range p.Models {
				models[j] = m
				if m.Thinking != nil {
					tc := *m.Thinking
					tc.SupportedLevels = slices.Clone(m.Thinking.SupportedLevels)
					models[j].Thinking = &tc
				}
			}
			out[i].Models = models
		}
		out[i].ThinkingLevels = slices.Clone(p.ThinkingLevels)
	}
	return out
}

func (h *Hub) ResolveRunnerForProject(preferredMemberID, projectID string, requiredRepos []string) (string, map[string]string, bool) {
	if len(requiredRepos) == 0 {
		requiredRepos = []string{"primary"}
	}
	var candidate string
	var paths map[string]string
	matches := 0
	for _, r := range h.ListOnlineRunners() {
		mapped := make(map[string]string, len(requiredRepos))
		for _, key := range requiredRepos {
			path := r.Repos[projectID+":"+key]
			if key == "" || key == "default" || key == "primary" {
				path = cmp.Or(path, r.Repos[projectID], r.Repos[projectID+":default"], r.Repos[projectID+":primary"])
			}
			if path == "" {
				break
			}
			mapped[key] = path
		}
		if len(mapped) != len(requiredRepos) {
			continue
		}
		if r.MemberID == preferredMemberID {
			return r.RunnerID, mapped, true
		}
		matches++
		candidate, paths = r.RunnerID, mapped
	}
	if matches == 1 {
		return candidate, paths, true
	}
	return "", nil, false
}

func (h *Hub) PickNoCodeRunner(preferredMemberID, provider, sandboxKey string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	eligible := func(r *registeredRunner) bool {
		return r != nil && r.Online && (r.MemberID == preferredMemberID || r.ShareNoCode) && slices.Contains(r.Providers, provider)
	}
	if sandboxKey != "" {
		entry := h.sticky[sandboxKey]
		if r := h.runners[entry.id]; eligible(r) {
			entry.lastUsed = time.Now()
			h.sticky[sandboxKey] = entry
			return r.RunnerID, true
		}
	}
	var owned, shared string
	for _, r := range h.runners {
		if !eligible(r) {
			continue
		}
		if r.MemberID == preferredMemberID {
			if owned == "" || r.RunnerID < owned {
				owned = r.RunnerID
			}
		} else if shared == "" || r.RunnerID < shared {
			shared = r.RunnerID
		}
	}
	id := cmp.Or(owned, shared)
	if id == "" {
		return "", false
	}
	if sandboxKey != "" {
		h.sticky[sandboxKey] = stickyRunner{id: id, lastUsed: time.Now()}
	}
	return id, true
}
