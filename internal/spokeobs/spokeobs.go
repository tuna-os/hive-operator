// Package spokeobs reads a spoke's state from its pod: /api/status, the
// persisted override journal in hive-state.json, and each agent's idle age.
//
// It is the one implementation of that read. The HiveSpoke controller calls
// it every reconcile, and cmd/hive-shadow-diff calls it to certify the
// controller against the shell jobs, so the promotion gate exercises the same
// input path that production takes.
package spokeobs

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// DashboardTokenSecret and DashboardTokenKey name the Secret, in each spoke
// namespace, that holds the token /api/status requires.
const (
	DashboardTokenSecret = "hive-secrets"
	DashboardTokenKey    = "HIVE_DASHBOARD_TOKEN"
)

// GovernorScript prints the governor: block of the spoke's runtime config.
const GovernorScript = `sed -n "/^governor:/,/^[a-z_]*:/p" /data/hive.yaml.runtime`

// agesScript prints "<agent> <seconds since last_kick>" per agent, -1 for
// never. last_kick lives in the state file as ISO-8601 with fractional
// seconds and a numeric offset. /api/status renders it as a human string
// ("9/6 9:35 AM EDT") that is not safely parseable, so read the file. Ages
// are computed in the pod because busybox `date -d` rejects that format
// outright.
const agesScript = `now=$(date -u +%s); jq -r '.agents | to_entries[] | "\(.key) \(.value.last_kick // "never")"' /data/hive-state.json 2>/dev/null | while read -r a t; do if [ "$t" = "never" ]; then echo "$a -1"; else e=$(date -u -d "$t" +%s 2>/dev/null) && echo "$a $((now-e))" || echo "$a -1"; fi; done`

// API is the slice of hiveclient.Client a read needs.
type API interface {
	Pod(ctx context.Context, ns string) (string, error)
	Secret(ctx context.Context, ns, name, key string) (string, error)
	GetJSON(ctx context.Context, ns, pod, token, path string, v any) error
	Sh(ctx context.Context, ns, pod, script string) (string, error)
}

// Agent is one agent entry as /api/status reports it, before folding in the
// runtime override journal, pins, or idle ages.
type Agent struct {
	Name          string `json:"name"`
	CLI           string `json:"cli"`
	Model         string `json:"model"`
	GovModel      string `json:"govModel"`
	Cadence       string `json:"cadence"`
	Effort        string `json:"reasoningEffort"`
	Mode          string `json:"mode"`
	Paused        bool   `json:"paused"`
	PausedTrigger string `json:"pausedTrigger"`
	PausedReason  string `json:"pausedReason"`
	OnDemand      *bool  `json:"onDemand"`
	// Liveness fields (watchdog/nudge).
	Busy          string `json:"busy"`
	LiveSummary   string `json:"liveSummary"`
	NeedsLogin    bool   `json:"needsLogin"`
	AuthKnown     bool   `json:"authKnown"`
	AuthAvailable bool   `json:"authAvailable"`
	Enabled       *bool  `json:"enabled"`
}

// IsOnDemand reports whether /api/status marked the agent on-demand.
func (a Agent) IsOnDemand() bool { return a.OnDemand != nil && *a.OnDemand }

// Status is the subset of /api/status this operator reads.
type Status struct {
	Timestamp string         `json:"timestamp"`
	Agents    []Agent        `json:"agents"`
	Budget    map[string]any `json:"budget"`
}

// Override is one agent's entry in the persisted override journal
// (hive-state.json). backend_override/model_override are the authority used
// at the next launch, ahead of whatever /api/status currently reports.
type Override struct {
	Backend string `json:"backend_override"`
	Model   string `json:"model_override"`
}

// RuntimeState is the subset of hive-state.json this operator reads.
type RuntimeState struct {
	Agents map[string]Override `json:"agents"`
}

// Placement is the backend and model the agent runs on: govModel over the
// display model (govModel is what the governor launches and what
// hive-rotate.sh reads), then the override journal over both, field by field.
// /api/status can lag a switch/model write, so the journal wins whenever it
// names a value.
func (a Agent) Placement(rt RuntimeState) (cli, model string) {
	cli, model = a.CLI, a.Model
	if a.GovModel != "" {
		model = a.GovModel
	}
	if o, ok := rt.Agents[a.Name]; ok {
		if o.Backend != "" {
			cli = o.Backend
		}
		if o.Model != "" {
			model = o.Model
		}
	}
	return cli, model
}

// Snapshot is one read of a spoke.
type Snapshot struct {
	// Pod and Token address the spoke's API for any call that follows.
	Pod, Token string
	Status     Status
	// Runtime is empty when hive-state.json could not be read.
	Runtime RuntimeState
	// Ages is seconds since each agent's last kick (-1: never). Empty when
	// the state file could not be read.
	Ages map[string]int64
}

// Read reads a spoke. Failing to find the pod, its token or /api/status is
// an error; the state file reads are best effort, as they were in each
// caller this replaced.
func Read(ctx context.Context, api API, ns string) (*Snapshot, error) {
	pod, err := api.Pod(ctx, ns)
	if err != nil {
		return nil, err
	}
	token, err := api.Secret(ctx, ns, DashboardTokenSecret, DashboardTokenKey)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Pod: pod, Token: token, Ages: map[string]int64{}}
	if err := api.GetJSON(ctx, ns, pod, token, "/api/status", &s.Status); err != nil {
		return nil, err
	}
	if out, err := api.Sh(ctx, ns, pod, agesScript); err == nil {
		s.Ages = parseAges(out)
	}
	if out, err := api.Sh(ctx, ns, pod, "cat /data/hive-state.json 2>/dev/null"); err == nil {
		_ = json.Unmarshal([]byte(out), &s.Runtime)
	}
	return s, nil
}

func parseAges(out string) map[string]int64 {
	ages := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			if v, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				ages[f[0]] = v
			}
		}
	}
	return ages
}

// Number reads a numeric budget field; ok is false when it is absent or not
// a number.
func Number(budget map[string]any, key string) (float64, bool) {
	if budget == nil {
		return 0, false
	}
	v, ok := budget[key].(float64)
	return v, ok
}
