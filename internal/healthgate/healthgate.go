// Package healthgate measures whether a HiveRelease target is healthy after an
// image change: the verdict every rollout step (preflight, rolling, soaking,
// rolling back) acts on.
//
// It holds no Kubernetes client or reconciler state. The Deployment, a pod
// lister and the probers are passed in, so every rule is testable without a
// cluster or a reconciler.
package healthgate

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
)

// Result is one measurement. OK=false, Unknown=false is a measured failure;
// Unknown=true means it could not be measured, and the caller retries rather
// than rolls back.
type Result struct {
	OK, Unknown bool
	Msg         string
	Pod         *corev1.Pod
	Restarts    int32
	Agents      []hivev1.AgentPlacementSnapshot
}

// Target is what to measure.
type Target struct {
	Deployment *appsv1.Deployment
	// Container is the container whose image the release owns.
	Container string
	// Spoke targets are judged by the hive's own /api/health and agent list.
	Spoke bool
	// HealthURL, for a non-spoke target, must answer 200. Empty means pod
	// readiness alone is enough.
	HealthURL string
}

// ListPods lists the pods in ns that match sel.
type ListPods func(ctx context.Context, ns string, sel labels.Selector) ([]corev1.Pod, error)

// SpokeProber reaches inside a hive spoke pod.
type SpokeProber interface {
	// Health returns the HTTP status of GET /api/health. An error means the
	// probe could not run, not that the spoke is unhealthy.
	Health(ctx context.Context, ns, pod string) (int, error)
	// Agents returns every agent's placement. An error means not measured.
	Agents(ctx context.Context, ns, pod string) ([]hivev1.AgentPlacementSnapshot, error)
}

// HTTPGetter fetches a URL and returns its HTTP status.
type HTTPGetter interface {
	Get(ctx context.Context, url string) (int, error)
}

// Probes are the ways Measure looks at a target. A nil prober that a target
// needs makes the result unknown.
type Probes struct {
	List  ListPods
	Spoke SpokeProber
	HTTP  HTTPGetter
}

// RolloutDone reports whether dep has finished rolling out, and if not, why.
func RolloutDone(dep *appsv1.Deployment) (bool, string) {
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	s := dep.Status
	switch {
	case s.ObservedGeneration < dep.Generation:
		return false, fmt.Sprintf("generation %d/%d observed", s.ObservedGeneration, dep.Generation)
	case s.UpdatedReplicas < want:
		return false, fmt.Sprintf("%d/%d updated", s.UpdatedReplicas, want)
	case s.Replicas > want:
		return false, fmt.Sprintf("%d old replicas terminating", s.Replicas-want)
	case s.ReadyReplicas < want:
		return false, fmt.Sprintf("%d/%d ready", s.ReadyReplicas, want)
	}
	return true, ""
}

// badWaiting are the container waiting reasons that mean the new image is
// broken, not merely starting.
var badWaiting = map[string]bool{
	"CrashLoopBackOff": true, "ImagePullBackOff": true, "ErrImagePull": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true, "InvalidImageName": true,
}

// Measure judges t. baseline<0 skips the restart check; otherwise a restart
// count above baseline is a failure.
func Measure(ctx context.Context, t Target, baseline int32, p Probes) Result {
	dep := t.Deployment
	if done, detail := RolloutDone(dep); !done {
		return Result{Msg: "deployment not ready: " + detail}
	}
	if dep.Spec.Replicas != nil && *dep.Spec.Replicas < 1 {
		return Result{Msg: "deployment scaled to 0"}
	}
	sel, err := metav1.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return Result{Unknown: true, Msg: "bad selector: " + err.Error()}
	}
	if p.List == nil {
		return Result{Unknown: true, Msg: "cannot list pods: no pod lister"}
	}
	pods, err := p.List(ctx, dep.Namespace, sel)
	if err != nil {
		return Result{Unknown: true, Msg: "cannot list pods: " + err.Error()}
	}
	var pod *corev1.Pod
	for i := range pods {
		pp := &pods[i]
		if pp.DeletionTimestamp != nil {
			continue
		}
		if pod == nil || pod.CreationTimestamp.Before(&pp.CreationTimestamp) {
			pod = pp
		}
	}
	if pod == nil {
		return Result{Msg: "no live pod"}
	}
	g := Result{Pod: pod}
	var cs *corev1.ContainerStatus
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == t.Container {
			cs = &pod.Status.ContainerStatuses[i]
		}
	}
	if cs == nil {
		g.Msg = "pod " + pod.Name + " has no status for container " + t.Container
		return g
	}
	g.Restarts = cs.RestartCount
	if w := cs.State.Waiting; w != nil && badWaiting[w.Reason] {
		g.Msg = "pod " + pod.Name + ": " + w.Reason
		return g
	}
	if baseline >= 0 && cs.RestartCount > baseline {
		g.Msg = fmt.Sprintf("pod %s restarted (%d → %d)", pod.Name, baseline, cs.RestartCount)
		return g
	}
	if !cs.Ready {
		g.Msg = "pod " + pod.Name + " not ready"
		return g
	}
	switch {
	case t.Spoke:
		if p.Spoke == nil {
			return Result{Unknown: true, Msg: "no hive probe"}
		}
		code, err := p.Spoke.Health(ctx, dep.Namespace, pod.Name)
		if err != nil {
			g.Unknown, g.Msg = true, err.Error()
			return g
		}
		if code != 200 {
			g.Msg = fmt.Sprintf("/api/health HTTP %d", code)
			return g
		}
		agents, err := p.Spoke.Agents(ctx, dep.Namespace, pod.Name)
		if err != nil {
			g.Unknown, g.Msg = true, err.Error()
			return g
		}
		g.Agents = agents
		g.OK, g.Msg = true, fmt.Sprintf("health 200, %d agents", len(agents))
	case t.HealthURL != "":
		if p.HTTP == nil {
			return Result{Unknown: true, Msg: "no http prober"}
		}
		code, err := p.HTTP.Get(ctx, t.HealthURL)
		if err != nil {
			g.Unknown, g.Msg = true, err.Error()
			return g
		}
		if code != 200 {
			g.Msg = fmt.Sprintf("%s HTTP %d", t.HealthURL, code)
			return g
		}
		g.OK, g.Msg = true, t.HealthURL+" 200"
	default:
		g.OK, g.Msg = true, "pod ready"
	}
	return g
}
