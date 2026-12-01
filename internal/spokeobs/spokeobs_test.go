package spokeobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// fakeAPI answers a read from fixed values; an error field set makes that
// call fail.
type fakeAPI struct {
	pod, token, status, state, ages string
	podErr, secretErr, statusErr    error
	stateErr, agesErr               error
	secretAsked                     [2]string
}

func (f *fakeAPI) Pod(context.Context, string) (string, error) { return f.pod, f.podErr }

func (f *fakeAPI) Secret(_ context.Context, _, name, key string) (string, error) {
	f.secretAsked = [2]string{name, key}
	return f.token, f.secretErr
}

func (f *fakeAPI) GetJSON(_ context.Context, _, pod, token, path string, v any) error {
	if f.statusErr != nil {
		return f.statusErr
	}
	if pod != f.pod || token != f.token || path != "/api/status" {
		return errors.New("unexpected call " + pod + " " + token + " " + path)
	}
	return json.Unmarshal([]byte(f.status), v)
}

func (f *fakeAPI) Sh(_ context.Context, _, _, script string) (string, error) {
	if script == agesScript {
		return f.ages, f.agesErr
	}
	if strings.Contains(script, "hive-state.json") {
		return f.state, f.stateErr
	}
	return "", errors.New("unexpected script")
}

func healthy() *fakeAPI {
	return &fakeAPI{
		pod: "hive-0", token: "tok",
		status: `{"timestamp":"2026-12-01T00:00:00Z","agents":[{"name":"scanner","cli":"muse","model":"Spark","govModel":"spark"}],"budget":{"BUDGET_PCT_USED":12.5}}`,
		state:  `{"agents":{"scanner":{"backend_override":"codex"}}}`,
		ages:   "scanner 30\nquality -1\nbroken x\n",
	}
}

func TestReadAssemblesSnapshot(t *testing.T) {
	f := healthy()
	s, err := Read(context.Background(), f, "hive")
	if err != nil {
		t.Fatal(err)
	}
	if f.secretAsked != [2]string{DashboardTokenSecret, DashboardTokenKey} {
		t.Errorf("token read from %v", f.secretAsked)
	}
	if s.Pod != "hive-0" || s.Token != "tok" || s.Status.Timestamp != "2026-12-01T00:00:00Z" || len(s.Status.Agents) != 1 {
		t.Errorf("snapshot = %+v", s)
	}
	if got := s.Runtime.Agents["scanner"].Backend; got != "codex" {
		t.Errorf("override journal backend = %q", got)
	}
	if len(s.Ages) != 2 || s.Ages["scanner"] != 30 || s.Ages["quality"] != -1 {
		t.Errorf("ages = %v (an unparseable line must be dropped)", s.Ages)
	}
	if v, ok := Number(s.Status.Budget, "BUDGET_PCT_USED"); !ok || v != 12.5 {
		t.Errorf("budget pct = %v, %v", v, ok)
	}
}

// The state file is best effort: a spoke whose hive-state.json cannot be read
// is still observed, with no overrides and no ages.
func TestReadToleratesStateFileFailures(t *testing.T) {
	f := healthy()
	f.stateErr, f.agesErr = errors.New("exec failed"), errors.New("exec failed")
	s, err := Read(context.Background(), f, "hive")
	if err != nil {
		t.Fatal(err)
	}
	if s.Runtime.Agents != nil || s.Ages == nil || len(s.Ages) != 0 {
		t.Errorf("runtime = %+v, ages = %v", s.Runtime, s.Ages)
	}
}

func TestReadFailsWithoutPodTokenOrStatus(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeAPI){
		"pod":    func(f *fakeAPI) { f.podErr = errors.New("no pod") },
		"token":  func(f *fakeAPI) { f.secretErr = errors.New("forbidden") },
		"status": func(f *fakeAPI) { f.statusErr = errors.New("502") },
	} {
		f := healthy()
		breakIt(f)
		if _, err := Read(context.Background(), f, "hive"); err == nil {
			t.Errorf("%s failure was not reported", name)
		}
	}
}

func TestPlacementFold(t *testing.T) {
	rt := RuntimeState{Agents: map[string]Override{
		"both":    {Backend: "codex", Model: "gpt-luna"},
		"backend": {Backend: "codex"},
	}}
	for _, c := range []struct {
		a              Agent
		wantCLI, wantM string
	}{
		{Agent{Name: "plain", CLI: "muse", Model: "Spark"}, "muse", "Spark"},
		{Agent{Name: "plain", CLI: "muse", Model: "Spark", GovModel: "spark"}, "muse", "spark"},
		{Agent{Name: "both", CLI: "muse", Model: "Spark", GovModel: "spark"}, "codex", "gpt-luna"},
		{Agent{Name: "backend", CLI: "muse", Model: "Spark", GovModel: "spark"}, "codex", "spark"},
	} {
		if cli, m := c.a.Placement(rt); cli != c.wantCLI || m != c.wantM {
			t.Errorf("%s: Placement = %s/%s, want %s/%s", c.a.Name, cli, m, c.wantCLI, c.wantM)
		}
	}
}

func TestContribDeploys(t *testing.T) {
	two := int32(2)
	got := ContribDeploys([]appsv1.Deployment{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "contrib-a"},
			Spec: appsv1.DeploymentSpec{Replicas: &two, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{Env: []corev1.EnvVar{{Name: "AGENT_BACKEND", Value: "codex"}, {Name: "AGENT_MODEL", Value: "gpt-luna"}, {Name: "OTHER", Value: "x"}}},
					{Env: []corev1.EnvVar{{Name: "AGENT_BACKEND", Value: "sidecar"}}},
				},
			}}},
		},
		// No replicas and no containers: kept, with zero values, not a panic.
		{ObjectMeta: metav1.ObjectMeta{Name: "contrib-b"}},
	})
	if len(got) != 2 {
		t.Fatalf("got %d deploys", len(got))
	}
	if a := got[0]; a.Name != "contrib-a" || a.Replicas != 2 || a.Backend != "codex" || a.Model != "gpt-luna" {
		t.Errorf("contrib-a = %+v (only the first container is read)", a)
	}
	if b := got[1]; b.Name != "contrib-b" || b.Replicas != 0 || b.Backend != "" {
		t.Errorf("contrib-b = %+v", b)
	}
}
