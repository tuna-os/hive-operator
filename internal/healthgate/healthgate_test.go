package healthgate

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
)

func i32(v int32) *int32 { return &v }

// dep is a fully rolled out one-replica Deployment.
func dep() *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "hive", Namespace: "hive", Generation: 3},
		Spec: appsv1.DeploymentSpec{
			Replicas: i32(1),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "hive"}},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: 3, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
	}
}

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// pod is a pod created at t0+age seconds whose "hive" container has the
// given readiness, restart count and waiting reason.
func pod(name string, age int, ready bool, restarts int32, waiting string) corev1.Pod {
	cs := corev1.ContainerStatus{Name: "hive", Ready: ready, RestartCount: restarts}
	if waiting != "" {
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting}
	}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(t0.Add(time.Duration(age) * time.Second))},
		Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{cs}},
	}
}

func list(pods ...corev1.Pod) ListPods {
	return func(context.Context, string, labels.Selector) ([]corev1.Pod, error) { return pods, nil }
}

type spoke struct {
	code      int
	healthErr error
	agents    []hivev1.AgentPlacementSnapshot
	agentsErr error
}

func (s spoke) Health(context.Context, string, string) (int, error) { return s.code, s.healthErr }
func (s spoke) Agents(context.Context, string, string) ([]hivev1.AgentPlacementSnapshot, error) {
	return s.agents, s.agentsErr
}

type getter struct {
	code int
	err  error
}

func (g getter) Get(context.Context, string) (int, error) { return g.code, g.err }

func TestRolloutDone(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*appsv1.Deployment)
		done bool
		why  string
	}{
		{"done", func(*appsv1.Deployment) {}, true, ""},
		{"nil replicas means one", func(d *appsv1.Deployment) { d.Spec.Replicas = nil }, true, ""},
		{"generation not observed", func(d *appsv1.Deployment) { d.Status.ObservedGeneration = 2 }, false, "generation 2/3 observed"},
		{"not updated", func(d *appsv1.Deployment) { d.Status.UpdatedReplicas = 0 }, false, "0/1 updated"},
		{"old replica terminating", func(d *appsv1.Deployment) { d.Status.Replicas = 2 }, false, "1 old replicas terminating"},
		{"not ready", func(d *appsv1.Deployment) { d.Status.ReadyReplicas = 0 }, false, "0/1 ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dep()
			tc.mut(d)
			done, why := RolloutDone(d)
			if done != tc.done || why != tc.why {
				t.Fatalf("RolloutDone = %v %q, want %v %q", done, why, tc.done, tc.why)
			}
		})
	}
}

func TestMeasure(t *testing.T) {
	ok := pod("new", 10, true, 0, "")
	agents := []hivev1.AgentPlacementSnapshot{{Name: "fix"}, {Name: "architect"}}
	listErr := func(context.Context, string, labels.Selector) ([]corev1.Pod, error) {
		return nil, errors.New("apiserver down")
	}
	deleting := pod("old", 20, true, 0, "")
	deleting.DeletionTimestamp = &metav1.Time{Time: t0}

	for _, tc := range []struct {
		name     string
		mut      func(*appsv1.Deployment)
		target   Target
		baseline int32
		probes   Probes
		ok, unk  bool
		msg      string
		pod      string
		restarts int32
		agents   int
	}{
		// measured failures
		{name: "rollout not done", mut: func(d *appsv1.Deployment) { d.Status.ReadyReplicas = 0 },
			probes: Probes{List: list(ok)}, msg: "deployment not ready: 0/1 ready"},
		{name: "scaled to zero", mut: func(d *appsv1.Deployment) {
			d.Spec.Replicas = i32(0)
			d.Status = appsv1.DeploymentStatus{ObservedGeneration: 3}
		},
			probes: Probes{List: list(ok)}, msg: "deployment scaled to 0"},
		{name: "no pod", probes: Probes{List: list()}, msg: "no live pod"},
		{name: "only a deleting pod", probes: Probes{List: list(deleting)}, msg: "no live pod"},
		{name: "container missing", target: Target{Container: "other"}, probes: Probes{List: list(ok)},
			msg: "pod new has no status for container other", pod: "new"},
		{name: "crash loop", probes: Probes{List: list(pod("new", 10, false, 4, "CrashLoopBackOff"))},
			msg: "pod new: CrashLoopBackOff", pod: "new", restarts: 4},
		{name: "image pull", probes: Probes{List: list(pod("new", 10, false, 0, "ImagePullBackOff"))},
			msg: "pod new: ImagePullBackOff", pod: "new"},
		{name: "restarted past baseline", baseline: 1, probes: Probes{List: list(pod("new", 10, true, 2, ""))},
			msg: "pod new restarted (1 → 2)", pod: "new", restarts: 2},
		{name: "container not ready", probes: Probes{List: list(pod("new", 10, false, 0, "ContainerCreating"))},
			msg: "pod new not ready", pod: "new"},
		{name: "spoke health 503", target: Target{Spoke: true}, probes: Probes{List: list(ok), Spoke: spoke{code: 503}},
			msg: "/api/health HTTP 503", pod: "new"},
		{name: "healthURL 500", target: Target{HealthURL: "http://hub/health"}, probes: Probes{List: list(ok), HTTP: getter{code: 500}},
			msg: "http://hub/health HTTP 500", pod: "new"},

		// could not measure
		{name: "bad selector", mut: func(d *appsv1.Deployment) {
			d.Spec.Selector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "app", Operator: "Bogus"}}}
		}, probes: Probes{List: list(ok)}, unk: true, msg: `bad selector: "Bogus" is not a valid label selector operator`},
		{name: "list fails", probes: Probes{List: listErr}, unk: true, msg: "cannot list pods: apiserver down"},
		{name: "no lister", unk: true, msg: "cannot list pods: no pod lister"},
		{name: "spoke without prober", target: Target{Spoke: true}, probes: Probes{List: list(ok)}, unk: true, msg: "no hive probe"},
		{name: "spoke health error", target: Target{Spoke: true}, probes: Probes{List: list(ok), Spoke: spoke{healthErr: errors.New("exec refused")}},
			unk: true, msg: "exec refused", pod: "new"},
		{name: "spoke agents error", target: Target{Spoke: true}, probes: Probes{List: list(ok), Spoke: spoke{code: 200, agentsErr: errors.New("initializing")}},
			unk: true, msg: "initializing", pod: "new"},
		{name: "healthURL without prober", target: Target{HealthURL: "http://hub/health"}, probes: Probes{List: list(ok)},
			unk: true, msg: "no http prober"},
		{name: "healthURL error", target: Target{HealthURL: "http://hub/health"}, probes: Probes{List: list(ok), HTTP: getter{err: errors.New("timeout")}},
			unk: true, msg: "timeout", pod: "new"},

		// healthy
		{name: "pod ready", probes: Probes{List: list(ok)}, ok: true, msg: "pod ready", pod: "new"},
		{name: "restarts at baseline pass", baseline: 2, probes: Probes{List: list(pod("new", 10, true, 2, ""))},
			ok: true, msg: "pod ready", pod: "new", restarts: 2},
		{name: "negative baseline skips restart check", baseline: -1, probes: Probes{List: list(pod("new", 10, true, 9, ""))},
			ok: true, msg: "pod ready", pod: "new", restarts: 9},
		{name: "newest live pod is judged", probes: Probes{List: list(pod("older", 5, false, 0, ""), ok, deleting)},
			ok: true, msg: "pod ready", pod: "new"},
		{name: "spoke healthy", target: Target{Spoke: true}, probes: Probes{List: list(ok), Spoke: spoke{code: 200, agents: agents}},
			ok: true, msg: "health 200, 2 agents", pod: "new", agents: 2},
		{name: "healthURL healthy", target: Target{HealthURL: "http://hub/health"}, probes: Probes{List: list(ok), HTTP: getter{code: 200}},
			ok: true, msg: "http://hub/health 200", pod: "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dep()
			if tc.mut != nil {
				tc.mut(d)
			}
			tgt := tc.target
			tgt.Deployment = d
			if tgt.Container == "" {
				tgt.Container = "hive"
			}
			g := Measure(context.Background(), tgt, tc.baseline, tc.probes)
			if g.OK != tc.ok || g.Unknown != tc.unk || g.Msg != tc.msg {
				t.Fatalf("Measure = ok=%v unknown=%v %q, want ok=%v unknown=%v %q", g.OK, g.Unknown, g.Msg, tc.ok, tc.unk, tc.msg)
			}
			gotPod := ""
			if g.Pod != nil {
				gotPod = g.Pod.Name
			}
			if gotPod != tc.pod || g.Restarts != tc.restarts || len(g.Agents) != tc.agents {
				t.Fatalf("Measure pod=%q restarts=%d agents=%d, want pod=%q restarts=%d agents=%d",
					gotPod, g.Restarts, len(g.Agents), tc.pod, tc.restarts, tc.agents)
			}
		})
	}
}
