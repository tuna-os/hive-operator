package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
)

func TestPoolRows(t *testing.T) {
	now := time.Date(2026, 9, 24, 17, 12, 0, 0, time.UTC)
	eta := metav1.NewTime(now.Add(90 * time.Minute))
	pools := []hivev1.UsagePool{{
		ObjectMeta: metav1.ObjectMeta{Name: "anthropic"},
		Spec:       hivev1.UsagePoolSpec{Provider: "anthropic"},
		Status: hivev1.UsagePoolStatus{
			Windows: []hivev1.UsageWindowStatus{
				{Name: "5h", UsedPercent: "91.0000", ReadingPercent: "91.0000", Consumed: "60.1000", Limit: "66.5882", LimitSource: "learned", Remaining: "6.4882", BurnPerHour: "4.3000", ExhaustionETA: &eta},
				{Name: "weekly", UsedPercent: "-1.0000", ReadingPercent: "-1", Consumed: "36.85", LimitSource: "none"},
			},
			Agents: []hivev1.AgentUsage{{Agent: "sec-check", Window: "5h", Consumed: "30.0000"}},
		},
	}}
	rows := poolRows(pools, now)
	if len(rows) != 2 || !rows[0].Hot || rows[0].ETA != "1h30m0s" || rows[0].Agents != "sec-check 30.00" {
		t.Fatalf("%+v", rows[0])
	}
	if !rows[1].Unknown || rows[1].Limit != "—" || rows[1].Used != "—" {
		t.Fatalf("unmeasured window must render as unmeasured, not 0 or 100: %+v", rows[1])
	}
}

func TestNum(t *testing.T) {
	for in, want := range map[string]string{
		"-1":         "—", // the "unmeasured" sentinel, never a number
		"-1.0000":    "—",
		"0":          "0.00",
		"6.4882":     "6.49",
		"99.999":     "100.00", // two decimals until the value itself reaches 100
		"100":        "100",
		"1234.567":   "1235",
		"-100":       "-100",
		"-250.4":     "-250",
		"-0.5":       "-0.50",
		"":           "", // not a number: shown as it came
		"learned":    "learned",
		"12 credits": "12 credits",
	} {
		if got := num(in); got != want {
			t.Errorf("num(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHumanAge(t *testing.T) {
	for _, tc := range []struct {
		secs int64
		text string
		warn bool
	}{
		{-1, "never", true}, // an agent that has never kicked is flagged
		{0, "0s", false},
		{59, "59s", false},
		{60, "1m", false},
		{3599, "59m", false},
		{3600, "1h0m", false},
		{4*3600 + 59*60, "4h59m", true}, // past the 4h line
		{4 * 3600, "4h0m", false},       // exactly 4h is not yet stale
		{4*3600 + 1, "4h0m", true},
	} {
		text, warn := humanAge(tc.secs)
		if text != tc.text || warn != tc.warn {
			t.Errorf("humanAge(%d) = (%q, %v), want (%q, %v)", tc.secs, text, warn, tc.text, tc.warn)
		}
	}
}

func dashScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := hivev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func serve(t *testing.T, c client.Client) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	(&Server{Client: c}).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec
}

// The page is the only place an operator sees an unreachable spoke, an agent
// that has not kicked in hours or a half-shared credential store, so each of
// those must reach the HTML as a flagged row, not a quiet one.
func TestHandlerRendersFleetState(t *testing.T) {
	observed := metav1.NewTime(time.Date(2026, 9, 24, 17, 12, 5, 0, time.UTC))
	spoke := &hivev1.HiveSpoke{
		ObjectMeta: metav1.ObjectMeta{Name: "tuna"},
		Spec:       hivev1.HiveSpokeSpec{Namespace: "hive-tuna", Org: "tuna-os"},
		Status: hivev1.HiveSpokeStatus{
			Reachable:  false,
			ObservedAt: &observed,
			Agents: []hivev1.AgentState{
				{Name: "zeta", Backend: "claude", IdleSeconds: 30},
				{Name: "alpha", Backend: "claude", Pinned: true, IdleSeconds: 5 * 3600},
				{Name: "mid", Paused: true, PausedTrigger: "budget", IdleSeconds: -1},
				{Name: "demand", OnDemand: true, Paused: true},
			},
			RotationPlanText: []string{"sec STRANDED", "scan keep"},
		},
	}
	auth := &hivev1.SharedAuth{
		ObjectMeta: metav1.ObjectMeta{Name: "claude"},
		Status: hivev1.SharedAuthStatus{
			PendingRepairs: []string{"fix the theme"},
			Namespaces: []hivev1.SharedAuthNamespaceStatus{
				{Namespace: "hive-tuna", CredentialPresent: true, Shared: map[string]bool{".claude": true, ".config": false}},
				{Namespace: "hive-empty", CredentialPresent: false},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(dashScheme(t)).WithObjects(spoke, auth).Build()

	rec := serve(t, c)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<span class="bad">unreachable</span>`,
		"17:12:05Z",
		`<span class="pill">pinned</span>`,
		`<span class="warn">5h0m</span>`,
		`<span class="warn">never</span>`,
		`<span class="bad">paused (budget)</span>`,
		`<span class="ok">on-demand</span>`,
		`<code><span class="warn">sec STRANDED</span></code>`,
		`<code>scan keep</code>`,
		`<span class="bad">.claude:ok .config:NO </span>`,
		`<span class="bad">EMPTY</span>`,
		`<li class="warn">fix the theme</li>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	// Agents are listed by spoke then name, whatever order the status holds them.
	if a, z := strings.Index(body, "<td>alpha"), strings.Index(body, "<td>zeta"); a < 0 || z < 0 || a > z {
		t.Errorf("agents not sorted by name: alpha at %d, zeta at %d", a, z)
	}
	// The on-demand agent counts as on-demand only, not also as paused.
	if !strings.Contains(body, "<td>tuna<td>hive-tuna<td>tuna-os<td>2<td>1<td>1<td>") {
		t.Errorf("spoke row should count 2 running, 1 paused, 1 on-demand: %s", body)
	}
}

func TestHandlerBudgetExhaustedSpoke(t *testing.T) {
	spoke := &hivev1.HiveSpoke{
		ObjectMeta: metav1.ObjectMeta{Name: "tuna"},
		Status:     hivev1.HiveSpokeStatus{Reachable: true, BudgetExhausted: true},
	}
	c := fake.NewClientBuilder().WithScheme(dashScheme(t)).WithObjects(spoke).Build()
	if body := serve(t, c).Body.String(); !strings.Contains(body, `<span class="bad">budget exhausted</span>`) {
		t.Errorf("an exhausted budget must be flagged: %s", body)
	}
}

// Only the spoke list is essential: a failure reading pools or shared-auth
// stores leaves the rest of the page up rather than blanking it.
func TestHandlerListFailures(t *testing.T) {
	failOn := func(kind string) client.Client {
		return fake.NewClientBuilder().WithScheme(dashScheme(t)).
			WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					switch list.(type) {
					case *hivev1.HiveSpokeList:
						if kind == "spokes" {
							return errors.New("spokes unavailable")
						}
					case *hivev1.UsagePoolList:
						if kind == "pools" {
							return errors.New("pools unavailable")
						}
					case *hivev1.SharedAuthList:
						if kind == "auths" {
							return errors.New("auths unavailable")
						}
					}
					return c.List(ctx, list, opts...)
				},
			}).Build()
	}

	rec := serve(t, failOn("spokes"))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "spokes unavailable") {
		t.Errorf("spoke list failure: status %d body %q", rec.Code, rec.Body.String())
	}
	for _, kind := range []string{"pools", "auths"} {
		rec := serve(t, failOn(kind))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<h1>hive fleet") {
			t.Errorf("%s list failure should still render the page: status %d", kind, rec.Code)
		}
	}
}
