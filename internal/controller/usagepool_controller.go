package controller

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiMeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tuna-os/ccleft"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
	"github.com/tuna-os/hive-operator/internal/metrics"
	"github.com/tuna-os/hive-operator/internal/usage"
)

const poolController = "usagepool"

// UsagePoolReconciler measures provider pools from the hive-usage sidecars.
//
// Observe-only by construction: it reads sidecars and a ConfigMap and writes
// only its own status and metrics. Rotation consumes the result (HiveSpoke
// spec.rotationUsageSource=UsagePool); a pool itself never acts.
type UsagePoolReconciler struct {
	client.Client
	Fetch usage.Fetcher
	// Readings reads ccleft serve (spec.ccleft). Default: HTTP.
	Readings usage.ReadingsFetcher
	Interval time.Duration
	Now      func() time.Time
}

// +kubebuilder:rbac:groups=hive.tunaos.org,resources=usagepools,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=hive.tunaos.org,resources=usagepools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch

// Limits on what a sidecar report may put into status.
//
// Agent and model names, and the text of a failed collection, start in the
// session logs, which the agents write. One status update carries all of
// them, together with the rotation reading and the pace verdict. If it is
// refused (a condition message past the CRD's 32768 bytes, or an object past
// the API server's size limit) none of it is stored, and rotation loses the
// pool's reading ten minutes later. So nothing from a report is copied into
// status without a limit, and the lists keep their most-consuming end.
const (
	maxStatusName     = 64  // bytes of an agent name, model name or fingerprint
	maxStatusError    = 300 // bytes of a source's error text
	maxStatusUnpriced = 16  // unpriced models listed per source
	maxStatusAgents   = 64  // agents listed per window
	maxStatusModels   = 8   // models listed per agent
)

// boundNames returns at most max names, each truncated to maxStatusName.
func boundNames(in []string, max int) []string {
	if len(in) == 0 {
		return nil
	}
	if len(in) > max {
		in = in[:max]
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, truncate(s, maxStatusName))
	}
	return out
}

// defaultSources maps a provider to the ccusage sources that can spend it.
func defaultSources(provider string) []string {
	switch provider {
	case "anthropic":
		return []string{"claude"}
	case "openai":
		return []string{"codex"}
	case "google":
		return []string{"antigravity", "gemini"}
	case "deepseek":
		return []string{"pi", "goose"}
	}
	return nil
}

func fmtNum(v float64) string {
	return strconv.FormatFloat(v, 'f', 4, 64)
}

func parseNum(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func metaTime(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	m := metav1.NewTime(t)
	return &m
}

// Reconcile implements the controller.
func (r *UsagePoolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var pool hivev1.UsagePool
	if err := r.Get(ctx, req.NamespacedName, &pool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	iv := r.Interval
	if iv == 0 {
		iv = 2 * time.Minute
	}
	now := time.Now().UTC()
	if r.Now != nil {
		now = r.Now().UTC()
	}
	mode := pool.Spec.Mode
	if mode == "" {
		mode = hivev1.ModeObserve
	}
	metrics.SetMode(poolController, pool.Name, string(mode))

	if err := r.evaluate(ctx, &pool, now); err != nil {
		metrics.ReconcileErrors.WithLabelValues(poolController, pool.Name).Inc()
		apiMeta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse,
			Reason: "Error", Message: err.Error(), ObservedGeneration: pool.Generation})
	}
	pool.Status.ObservedAt = metaTime(now)
	if err := r.Status().Update(ctx, &pool); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: iv}, nil
}

func (r *UsagePoolReconciler) namespaces(ctx context.Context, pool *hivev1.UsagePool) ([]string, error) {
	if len(pool.Spec.Namespaces) > 0 {
		return append([]string(nil), pool.Spec.Namespaces...), nil
	}
	var spokes hivev1.HiveSpokeList
	if err := r.List(ctx, &spokes); err != nil {
		return nil, err
	}
	var out []string
	for _, s := range spokes.Items {
		out = append(out, s.Spec.Namespace)
	}
	sort.Strings(out)
	return out, nil
}

// reading returns the provider reading for one window, or an unknown one when
// there is no reading or it is stale.
func (r *UsagePoolReconciler) readings(ctx context.Context, pool *hivev1.UsagePool, now time.Time) (usage.ProbeReading, time.Time, string) {
	ref := pool.Spec.Reading
	if ref == nil {
		return usage.ProbeReading{Percent: -1}, time.Time{}, "no reading configured"
	}
	var cm corev1.ConfigMap
	if err := r.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, &cm); err != nil {
		return usage.ProbeReading{Percent: -1}, time.Time{}, "reading: " + err.Error()
	}
	all, at := usage.ParseProbeConfigMap(cm.Data)
	key := ref.Key
	if key == "" {
		key = pool.Spec.Provider
	}
	maxAge := 30 * time.Minute
	if ref.MaxAge != nil {
		maxAge = ref.MaxAge.Duration
	}
	if at.IsZero() || now.Sub(at) > maxAge {
		return usage.ProbeReading{Percent: -1}, at, fmt.Sprintf("reading stale (updated_at %s)", at.Format(time.RFC3339))
	}
	pr, ok := all[key]
	if !ok {
		return usage.ProbeReading{Percent: -1}, at, "reading has no key " + key
	}
	return pr, at, ""
}

// ccleftReading reads the pool's account from ccleft serve. It returns the
// reading when it is usable (a measured verdict no older than maxAge) and
// records what it saw in status.account either way; a nil reading plus a
// note means "fall back to the ConfigMap".
func (r *UsagePoolReconciler) ccleftReading(ctx context.Context, pool *hivev1.UsagePool, now time.Time) (*ccleft.Reading, string) {
	rd, _, note := r.ccleftFetch(ctx, pool, now)
	return rd, note
}

// ccleftFetch is ccleftReading plus the whole /readings document (nil when
// ccleft could not be read), which the rotation reading needs.
func (r *UsagePoolReconciler) ccleftFetch(ctx context.Context, pool *hivev1.UsagePool, now time.Time) (*ccleft.Reading, *usage.CcleftOutput, string) {
	ref := pool.Spec.Ccleft
	if ref == nil {
		pool.Status.Account = nil
		return nil, nil, ""
	}
	prov := ccleft.Provider(ref.Provider)
	if prov == "" {
		prov = usage.CcleftProvider(pool.Spec.Provider)
	}
	acct := &hivev1.ProviderAccountStatus{Source: "configmap", Provider: string(prov)}
	pool.Status.Account = acct
	f := r.Readings
	if f == nil {
		f = &usage.HTTPReadingsFetcher{}
	}
	out, err := f.Readings(ctx, ref.URL)
	if err != nil {
		acct.Error = "ccleft unavailable: " + err.Error()
		return nil, nil, acct.Error
	}
	rd, err := usage.SelectCcleftReading(out, prov, ref.Account)
	if err != nil {
		acct.Error = err.Error()
		return nil, out, acct.Error
	}
	acct.Account, acct.State, acct.Cause, acct.Plan = rd.Account, string(rd.State), rd.Cause, rd.Plan
	acct.Stale, acct.FetchedAt, acct.Homes = rd.Stale, metaTime(rd.FetchedAt), rd.Homes
	if rd.RetryAt != nil {
		acct.RetryAt = metaTime(*rd.RetryAt)
	}
	maxAge := 30 * time.Minute
	if ref.MaxAge != nil {
		maxAge = ref.MaxAge.Duration
	}
	if err := usage.CcleftUsable(rd, now, maxAge); err != nil {
		acct.Error = err.Error()
		return nil, out, acct.Error
	}
	acct.Source = "ccleft"
	return &rd, out, ""
}

// rotationReading reduces the pool to hive-rotate.sh's probe line: ccleft's
// /readings through ccleft_probe when ccleft answered, else the ConfigMap
// value when it is fresh, else unmeasured. It also returns the pace samples
// that reading yields (hive-pace record / ccleft_kiro_sample).
func rotationReading(pool *hivev1.UsagePool, out *usage.CcleftOutput, cm map[string]string, cmAt time.Time, cmFresh bool, now time.Time) (*hivev1.PoolRotationReading, []usage.PaceSample) {
	p := pool.Spec.Provider
	rr := &hivev1.PoolRotationReading{Percent: -1, Source: "none", ComputedAt: metaTime(now)}
	var samples []usage.PaceSample
	if out != nil {
		// A pinned account is the only account allowed to speak for this
		// pool; another account on the same provider must not drive rotation.
		if ref := pool.Spec.Ccleft; ref != nil && ref.Account != "" {
			prov := ccleft.Provider(ref.Provider)
			if prov == "" {
				prov = usage.CcleftProvider(p)
			}
			out = usage.ScopeToAccount(out, prov, ref.Account)
		}
		l := usage.CcleftProbe(out, p, now, 0, 0)
		rr.Percent, rr.Note, rr.Source = int32(l.Percent), l.Note, "ccleft"
		at, ok := usage.MeasuredAt(out, p)
		if ok {
			rr.MeasuredAt = metaTime(at)
		}
		ts := now.Unix()
		if ok {
			ts = at.Unix()
		}
		switch p {
		case "kiro":
			if s, ok := usage.CcleftKiroSample(out, now, 0, 0); ok {
				samples = append(samples, s)
			} else if s, ok := usage.SampleFromLine(p, l, ts); ok {
				samples = append(samples, s)
			}
		case "anthropic":
			if lim := usage.CcleftAnthropicLimits(out, now, 0, 0); len(lim) > 0 {
				for _, s := range lim {
					samples = append(samples, usage.PaceSample{TS: ts, Provider: p, Slot: s.Slot, Pct: float64(s.Percent), Reset: s.ResetsAt.Unix()})
				}
			} else if s, ok := usage.SampleFromLine(p, l, ts); ok {
				samples = append(samples, s)
			}
		default:
			if s, ok := usage.SampleFromLine(p, l, ts); ok {
				samples = append(samples, s)
			}
		}
		return rr, samples
	}
	if cmFresh {
		key := p
		if pool.Spec.Reading != nil && pool.Spec.Reading.Key != "" {
			key = pool.Spec.Reading.Key
		}
		v, ok := cm[key]
		if !ok {
			v = "unknown unpublished"
		}
		l := usage.PublishedToProbe(v)
		rr.Percent, rr.Note, rr.Source, rr.MeasuredAt = int32(l.Percent), l.Note, "configmap", metaTime(cmAt)
		// Stamped with the publication time, not now: the pool reconciles
		// every 2 minutes and one publication must stay one sample.
		if s, ok := usage.SampleFromLine(p, l, cmAt.Unix()); ok {
			samples = append(samples, s)
		}
		return rr, samples
	}
	rr.Note = "unmeasured (ccleft and the ConfigMap both unavailable)"
	return rr, nil
}

func providerWindowStatus(w ccleft.Window) *hivev1.ProviderWindowStatus {
	num := func(v *float64) string {
		if v == nil {
			return ""
		}
		return fmtNum(*v)
	}
	ps := &hivev1.ProviderWindowStatus{ID: w.ID, Kind: string(w.Kind), Scope: w.Scope, Unit: w.Unit,
		Used: num(w.Used), Limit: num(w.Limit), Remaining: num(w.Remaining), RemainingPercent: num(w.RemainingPct)}
	if w.ResetsAt != nil {
		ps.ResetsAt = metaTime(w.ResetsAt.UTC())
	}
	return ps
}

type windowPlan struct {
	spec    hivev1.UsageWindowSpec
	reading usage.Reading
	start   time.Time
	resets  time.Time
	// source of reading: ccleft, configmap or none.
	source   string
	provider *hivev1.ProviderWindowStatus
}

func (r *UsagePoolReconciler) evaluate(ctx context.Context, pool *hivev1.UsagePool, now time.Time) error {
	unit := usage.Unit(pool.Spec.Unit)
	if unit == "" {
		unit = usage.UnitCostUSD
	}
	sources := pool.Spec.Sources
	if len(sources) == 0 {
		sources = defaultSources(pool.Spec.Provider)
	}
	want := map[string]bool{}
	for _, s := range sources {
		want[s] = true
	}
	nss, err := r.namespaces(ctx, pool)
	if err != nil {
		return err
	}
	probe, readingAt, readingNote := r.readings(ctx, pool, now)
	cc, ccOut, ccNote := r.ccleftFetch(ctx, pool, now)
	r.paceReading(ctx, pool, ccOut, readingNote == "", readingAt, now)
	scope := ""
	if pool.Spec.Ccleft != nil {
		scope = pool.Spec.Ccleft.Scope
	}

	// Place every window, then ask each sidecar for all starts in one call.
	plans := make([]windowPlan, 0, len(pool.Spec.Windows))
	recentStart := now.Add(-time.Hour).Truncate(time.Second)
	since := []time.Time{recentStart}
	nFrom := map[string]int{}
	for _, w := range pool.Spec.Windows {
		// ccleft first — the provider's own remaining/reset for this exact
		// window — then the bash ConfigMap, window by window.
		rd := probe.Reading(w.ReadingSlot, readingAt)
		src := "configmap"
		var pw *hivev1.ProviderWindowStatus
		if cc != nil {
			if cw, ok := usage.PickCcleftWindow(*cc, w.CcleftWindow, scope, w.Duration.Duration); ok {
				pw = providerWindowStatus(cw)
				if crd := usage.CcleftReading(cw, cc.FetchedAt); crd.Known() {
					rd, src = crd, "ccleft"
				}
			}
		}
		if !rd.Known() {
			src = "none"
		}
		nFrom[src]++
		start, resets := usage.WindowStart(now, w.Duration.Duration, rd)
		start = start.Truncate(time.Second)
		plans = append(plans, windowPlan{spec: w, reading: rd, start: start, resets: resets, source: src, provider: pw})
		since = append(since, start)
	}

	// Fetch, de-duplicating shared stores by fingerprint: the fleet's
	// .claude/.gemini/.codex are one PVC mounted by every spoke, and counting
	// each spoke's view of it would triple the pool.
	type counted struct {
		rep *usage.Report
		ok  map[string]bool // source → counted from this namespace
	}
	seenStore := map[string]string{} // source\x00fingerprint → namespace
	var got []counted
	pool.Status.Sources = nil
	var fetchErrs []string
	for _, ns := range nss {
		rep, err := r.Fetch.Fetch(ctx, ns, pool.Spec.SidecarPort, since)
		if err != nil {
			fetchErrs = append(fetchErrs, ns+": "+err.Error())
			for s := range want {
				pool.Status.Sources = append(pool.Status.Sources, hivev1.UsageSourceStatus{Namespace: ns, Source: s, Error: err.Error()})
				metrics.UsageSourceUp.WithLabelValues(pool.Name, ns, s, "false").Set(0)
			}
			continue
		}
		c := counted{rep: rep, ok: map[string]bool{}}
		for _, st := range rep.Sources {
			if !want[st.Source] {
				continue
			}
			ss := hivev1.UsageSourceStatus{Namespace: ns, Source: st.Source, Fingerprint: truncate(st.Fingerprint, maxStatusName),
				OK: st.OK, Primed: st.Primed, Error: truncate(st.Error, maxStatusError), LastSuccess: metaTime(st.LastSuccess),
				UnpricedModels: boundNames(st.UnpricedModels, maxStatusUnpriced)}
			key := st.Source + "\x00" + st.Fingerprint
			if st.OK {
				if prev, dup := seenStore[key]; dup && st.Fingerprint != "" {
					ss.Counted = false
					ss.Error = "same store as " + prev
				} else {
					seenStore[key] = ns
					ss.Counted = true
					c.ok[st.Source] = true
				}
			}
			pool.Status.Sources = append(pool.Status.Sources, ss)
			metrics.UsageSourceUp.WithLabelValues(pool.Name, ns, st.Source, strconv.FormatBool(ss.Counted)).Set(b2f(st.OK))
		}
		got = append(got, c)
	}

	sum := func(start time.Time) (float64, map[string]float64, map[string]map[string]float64) {
		total := 0.0
		byAgent := map[string]float64{}
		byAgentModel := map[string]map[string]float64{}
		for _, c := range got {
			w := c.rep.Window(start)
			if w == nil {
				continue
			}
			for _, row := range w.Rows {
				if !c.ok[row.Source] || row.Provider != pool.Spec.Provider {
					continue
				}
				v := unit.Value(row.Tokens)
				total += v
				byAgent[row.Agent] += v
				if byAgentModel[row.Agent] == nil {
					byAgentModel[row.Agent] = map[string]float64{}
				}
				byAgentModel[row.Agent][row.Model] += v
			}
		}
		return total, byAgent, byAgentModel
	}

	recent, _, _ := sum(recentStart)
	prev := map[string]hivev1.UsageWindowStatus{}
	for _, w := range pool.Status.Windows {
		prev[w.Name] = w
	}
	pool.Status.Windows = nil
	pool.Status.Agents = nil
	metrics.AgentUsage.DeletePartialMatch(map[string]string{"pool": pool.Name})
	for _, p := range plans {
		consumed, byAgent, byAgentModel := sum(p.start)
		limit := 0.0
		if p.spec.Limit != "" {
			limit = parseNum(p.spec.Limit)
		}
		res := usage.Evaluate(usage.WindowInput{
			Now: now, Duration: p.spec.Duration.Duration, Consumed: consumed,
			RecentConsumed: recent, RecentSpan: time.Hour,
			ConfiguredLimit: limit, PreviousLearned: parseNum(prev[p.spec.Name].Learned),
			Reading: p.reading,
		})
		used := usage.UsedPercent(p.reading, res)
		ws := hivev1.UsageWindowStatus{
			Name: p.spec.Name, Start: metaTime(res.Start), ResetsAt: metaTime(res.ResetsAt),
			Consumed: fmtNum(consumed), LimitSource: res.LimitSource,
			UsedPercent: fmtNum(used), ReadingPercent: fmtNum(p.reading.Percent),
			BurnPerHour: fmtNum(res.BurnPerHour), ExhaustionETA: metaTime(res.ExhaustionETA),
		}
		if !p.reading.Known() {
			ws.ReadingPercent = "-1"
		}
		ws.ReadingSource, ws.ProviderWindow = p.source, p.provider
		if res.Limit > 0 {
			ws.Limit, ws.Remaining = fmtNum(res.Limit), fmtNum(res.Remaining)
		}
		if res.Learned > 0 {
			ws.Learned = fmtNum(res.Learned)
		}
		pool.Status.Windows = append(pool.Status.Windows, ws)

		labels := []string{pool.Name, pool.Spec.Provider, p.spec.Name}
		metrics.UsageRatio.WithLabelValues(labels...).Set(res.Ratio)
		src := "ccusage"
		switch {
		case p.source == "ccleft":
			src = "ccleft"
		case p.reading.Known():
			src = "reading"
		}
		metrics.UsedPercentPool.DeletePartialMatch(map[string]string{"pool": pool.Name, "window": p.spec.Name})
		metrics.UsedPercentPool.WithLabelValues(pool.Name, pool.Spec.Provider, p.spec.Name, src).Set(used)
		metrics.ReadingPercent.WithLabelValues(labels...).Set(p.reading.Percent)
		metrics.Consumed.WithLabelValues(pool.Name, pool.Spec.Provider, p.spec.Name, string(unit)).Set(consumed)
		metrics.Remaining.WithLabelValues(pool.Name, pool.Spec.Provider, p.spec.Name, string(unit)).Set(res.Remaining)
		metrics.BurnPerHour.WithLabelValues(pool.Name, pool.Spec.Provider, p.spec.Name, string(unit)).Set(res.BurnPerHour)
		metrics.Limit.DeletePartialMatch(map[string]string{"pool": pool.Name, "window": p.spec.Name})
		if res.Limit > 0 {
			metrics.Limit.WithLabelValues(pool.Name, pool.Spec.Provider, p.spec.Name, string(unit), res.LimitSource).Set(res.Limit)
		}
		eta := -1.0
		if !res.ExhaustionETA.IsZero() {
			eta = res.ExhaustionETA.Sub(now).Seconds()
		}
		metrics.ExhaustionETA.WithLabelValues(labels...).Set(eta)

		agents := make([]string, 0, len(byAgent))
		for a := range byAgent {
			agents = append(agents, a)
		}
		sort.Slice(agents, func(i, j int) bool { return byAgent[agents[i]] > byAgent[agents[j]] })
		if len(agents) > maxStatusAgents {
			agents = agents[:maxStatusAgents]
		}
		for _, a := range agents {
			share := 0.0
			if consumed > 0 {
				share = byAgent[a] / consumed
			}
			models := make([]string, 0, len(byAgentModel[a]))
			for m := range byAgentModel[a] {
				models = append(models, m)
			}
			bm := byAgentModel[a]
			sort.Slice(models, func(i, j int) bool { return bm[models[i]] > bm[models[j]] })
			name := truncate(a, maxStatusName)
			pool.Status.Agents = append(pool.Status.Agents, hivev1.AgentUsage{Agent: name, Window: p.spec.Name,
				Consumed: fmtNum(byAgent[a]), Share: fmtNum(share), Models: boundNames(models, maxStatusModels)})
			metrics.AgentUsage.WithLabelValues(pool.Name, pool.Spec.Provider, name, p.spec.Name, string(unit)).Set(byAgent[a])
		}
	}

	status, reason, msg := metav1.ConditionTrue, "Measured", fmt.Sprintf("%d window(s) from %d namespace(s)", len(plans), len(got))
	switch {
	case len(got) == 0:
		status, reason, msg = metav1.ConditionFalse, "NoSidecar", fmt.Sprintf("no hive-usage sidecar answered: %v", fetchErrs)
	case len(fetchErrs) > 0:
		reason, msg = "Partial", fmt.Sprintf("%s; unreachable: %v", msg, fetchErrs)
	}
	apiMeta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{Type: "Ready", Status: status, Reason: reason,
		Message: msg, ObservedGeneration: pool.Generation})
	rs, rr, rm := metav1.ConditionTrue, "Fresh", "provider reading is fresh"
	notes := strings.Join(nonEmpty(ccNote, readingNote), "; ")
	switch {
	case nFrom["none"] == len(plans) && len(plans) > 0:
		rs, rr, rm = metav1.ConditionFalse, "Unavailable", notes
		if notes == "" {
			rm = "no window has a provider reading"
		}
	case nFrom["ccleft"] == len(plans) && len(plans) > 0:
		rr, rm = "Ccleft", "every window read from ccleft"
	case pool.Spec.Ccleft != nil:
		rr = "Fallback"
		rm = fmt.Sprintf("%d window(s) from ccleft, %d from the ConfigMap, %d unread", nFrom["ccleft"], nFrom["configmap"], nFrom["none"])
		if notes != "" {
			rm += ": " + notes
		}
	case nFrom["none"] > 0 || readingNote != "":
		rs, rr, rm = metav1.ConditionFalse, "Unavailable", notes
	}
	apiMeta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{Type: "Reading", Status: rs, Reason: rr,
		Message: rm, ObservedGeneration: pool.Generation})
	var unpriced []string
	for _, s := range pool.Status.Sources {
		if s.Counted {
			unpriced = append(unpriced, s.UnpricedModels...)
		}
	}
	if len(unpriced) > 0 && unit == usage.UnitCostUSD {
		more := ""
		if n := len(unpriced) - maxStatusUnpriced; n > 0 {
			unpriced, more = unpriced[:maxStatusUnpriced], fmt.Sprintf(" and %d more", n)
		}
		apiMeta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{Type: "Priced", Status: metav1.ConditionFalse,
			Reason: "UnpricedModels", ObservedGeneration: pool.Generation,
			Message: fmt.Sprintf("ccusage cannot price %v%s; their cost counts as 0 — add pricingOverrides to the sidecar's ccusage.json", unpriced, more)})
	} else {
		apiMeta.SetStatusCondition(&pool.Status.Conditions, metav1.Condition{Type: "Priced", Status: metav1.ConditionTrue,
			Reason: "AllPriced", Message: "every model consumed is priced", ObservedGeneration: pool.Generation})
	}
	return nil
}

// paceReading fills status.rotationReading, records pace samples and
// recomputes the pace verdict.
func (r *UsagePoolReconciler) paceReading(ctx context.Context, pool *hivev1.UsagePool, out *usage.CcleftOutput, cmFresh bool, cmAt time.Time, now time.Time) {
	var cm map[string]string
	if ref := pool.Spec.Reading; ref != nil && cmFresh {
		var c corev1.ConfigMap
		if err := r.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, &c); err == nil {
			cm = c.Data
		} else {
			cmFresh = false
		}
	}
	rr, samples := rotationReading(pool, out, cm, cmAt, cmFresh && pool.Spec.Reading != nil, now)
	pool.Status.RotationReading = rr
	recordSamples(pool, samples, now)
	computePace(pool, now)
}

// SetupWithManager wires the controller.
func (r *UsagePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&hivev1.UsagePool{}).Complete(r)
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
