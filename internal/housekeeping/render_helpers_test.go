package housekeeping

import (
	"reflect"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
)

func TestComponentDefaultsFromName(t *testing.T) {
	for _, c := range []struct {
		job  hivev1.HousekeepingJob
		want string
	}{
		{hivev1.HousekeepingJob{Name: "hive-tiers"}, "tiers"},
		{hivev1.HousekeepingJob{Name: "tiers"}, "tiers"},
		{hivev1.HousekeepingJob{Name: "hive-hive-x"}, "hive-x"},
		{hivev1.HousekeepingJob{Name: "hive-tiers", Component: "rotation"}, "rotation"},
	} {
		if got := Component(c.job); got != c.want {
			t.Errorf("Component(%+v) = %q, want %q", c.job, got, c.want)
		}
	}
}

func TestNamespaceAndScriptsConfigMapDefaults(t *testing.T) {
	empty := &hivev1.HiveHousekeeping{}
	if got := Namespace(empty); got != DefaultNamespace {
		t.Errorf("Namespace default = %q, want %q", got, DefaultNamespace)
	}
	if got := ScriptsConfigMap(empty); got != DefaultScripts {
		t.Errorf("ScriptsConfigMap default = %q, want %q", got, DefaultScripts)
	}
	set := &hivev1.HiveHousekeeping{Spec: hivev1.HiveHousekeepingSpec{Namespace: "ops", ScriptsConfigMap: "my-scripts"}}
	if got := Namespace(set); got != "ops" {
		t.Errorf("Namespace override = %q", got)
	}
	if got := ScriptsConfigMap(set); got != "my-scripts" {
		t.Errorf("ScriptsConfigMap override = %q", got)
	}
}

// The component label is derived from the job, so a template label cannot
// re-point a job at another component; other template labels are carried.
func TestLabelsComponentWinsOverTemplate(t *testing.T) {
	hk := &hivev1.HiveHousekeeping{}
	hk.Spec.Template.Labels = map[string]string{
		"team":                        "fleet",
		"app.kubernetes.io/component": "spoofed",
	}
	got := Labels(hk, hivev1.HousekeepingJob{Name: "hive-tiers"})
	want := map[string]string{
		"app.kubernetes.io/name":      "hive-ops",
		"app.kubernetes.io/component": "tiers",
		"team":                        "fleet",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Labels = %v, want %v", got, want)
	}
}

func TestRenderJobOverridesTemplate(t *testing.T) {
	tmplDeadline, jobDeadline := int64(100), int64(200)
	tz := "Europe/Berlin"
	hk := &hivev1.HiveHousekeeping{}
	hk.Spec.Template.Env = []corev1.EnvVar{{Name: "FROM", Value: "template"}}
	hk.Spec.Template.StartingDeadlineSeconds = &tmplDeadline
	hk.Spec.Template.ActiveDeadlineSeconds = &tmplDeadline
	hk.Spec.Template.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
	}
	jobRes := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
	}

	cj := Render(hk, hivev1.HousekeepingJob{
		Name: "hive-x", Schedule: "0 * * * *", Script: "x.sh", Args: []string{"--dry", "a b"},
		TimeZone: &tz, Suspend: true,
		Env:                     []corev1.EnvVar{{Name: "FROM", Value: "job"}},
		Resources:               &jobRes,
		StartingDeadlineSeconds: &jobDeadline,
		ActiveDeadlineSeconds:   &jobDeadline,
	})
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]

	if len(c.Env) != 1 || c.Env[0].Value != "job" {
		t.Errorf("env = %+v, want the job's env to replace the template's", c.Env)
	}
	if got := c.Resources.Requests.Cpu().String(); got != "500m" {
		t.Errorf("cpu request = %s, want the job's 500m", got)
	}
	if got := *cj.Spec.StartingDeadlineSeconds; got != 200 {
		t.Errorf("startingDeadlineSeconds = %d, want 200", got)
	}
	if got := *cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds; got != 200 {
		t.Errorf("activeDeadlineSeconds = %d, want 200", got)
	}
	if want := []string{"bash", "/scripts/x.sh", "--dry", "a b"}; !reflect.DeepEqual(c.Command, want) {
		t.Errorf("command = %q, want %q", c.Command, want)
	}
	if cj.Spec.TimeZone == nil || *cj.Spec.TimeZone != tz {
		t.Errorf("timeZone = %v, want %q", cj.Spec.TimeZone, tz)
	}
	if cj.Spec.Suspend == nil || !*cj.Spec.Suspend {
		t.Errorf("suspend = %v, want true", cj.Spec.Suspend)
	}
}

func TestRenderFallsBackToTemplate(t *testing.T) {
	tmplDeadline := int64(100)
	backoff := int32(2)
	hk := &hivev1.HiveHousekeeping{}
	hk.Spec.Template.Env = []corev1.EnvVar{{Name: "FROM", Value: "template"}}
	hk.Spec.Template.StartingDeadlineSeconds = &tmplDeadline
	hk.Spec.Template.BackoffLimit = &backoff
	hk.Spec.Template.ConcurrencyPolicy = string(batchv1.AllowConcurrent)

	cj := Render(hk, hivev1.HousekeepingJob{Name: "hive-x", Schedule: "* * * * *", Script: "x.sh"})
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]

	if len(c.Env) != 1 || c.Env[0].Value != "template" {
		t.Errorf("env = %+v, want the template's", c.Env)
	}
	if got := *cj.Spec.StartingDeadlineSeconds; got != 100 {
		t.Errorf("startingDeadlineSeconds = %d, want the template's 100", got)
	}
	if got := *cj.Spec.JobTemplate.Spec.BackoffLimit; got != 2 {
		t.Errorf("backoffLimit = %d, want the template's 2", got)
	}
	if cj.Spec.ConcurrencyPolicy != batchv1.AllowConcurrent {
		t.Errorf("concurrencyPolicy = %q, want Allow", cj.Spec.ConcurrencyPolicy)
	}
	if cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds != nil {
		t.Errorf("activeDeadlineSeconds = %d, want unset", *cj.Spec.JobTemplate.Spec.ActiveDeadlineSeconds)
	}
	if got := *cj.Spec.Suspend; got {
		t.Error("suspend = true, want false when the job does not suspend")
	}
}

// Render defaults history limits and backoff when the template omits them.
func TestRenderDefaultLimits(t *testing.T) {
	cj := Render(&hivev1.HiveHousekeeping{}, hivev1.HousekeepingJob{Name: "hive-x", Schedule: "* * * * *", Script: "x.sh"})
	if got := *cj.Spec.SuccessfulJobsHistoryLimit; got != 3 {
		t.Errorf("successfulJobsHistoryLimit = %d, want 3", got)
	}
	if got := *cj.Spec.FailedJobsHistoryLimit; got != 1 {
		t.Errorf("failedJobsHistoryLimit = %d, want 1", got)
	}
	if got := *cj.Spec.JobTemplate.Spec.BackoffLimit; got != 6 {
		t.Errorf("backoffLimit = %d, want 6", got)
	}
}

// A zero template limit is a real value (keep no history), not "unset".
func TestRenderZeroHistoryLimitIsKept(t *testing.T) {
	zero := int32(0)
	hk := &hivev1.HiveHousekeeping{}
	hk.Spec.Template.SuccessfulJobsHistoryLimit = &zero
	cj := Render(hk, hivev1.HousekeepingJob{Name: "hive-x", Schedule: "* * * * *", Script: "x.sh"})
	if got := *cj.Spec.SuccessfulJobsHistoryLimit; got != 0 {
		t.Errorf("successfulJobsHistoryLimit = %d, want 0", got)
	}
}

// The pod template labels are a copy: editing them must not edit the
// CronJob's own labels.
func TestRenderPodLabelsAreACopy(t *testing.T) {
	cj := Render(&hivev1.HiveHousekeeping{}, hivev1.HousekeepingJob{Name: "hive-x", Schedule: "* * * * *", Script: "x.sh"})
	pod := cj.Spec.JobTemplate.Spec.Template.Labels
	if !reflect.DeepEqual(pod, cj.Labels) {
		t.Fatalf("pod labels %v, cronjob labels %v: want equal", pod, cj.Labels)
	}
	pod["mutated"] = "yes"
	if _, ok := cj.Labels["mutated"]; ok {
		t.Error("pod label edit leaked into the CronJob labels")
	}
}

func TestFirstPointerHelpersCopy(t *testing.T) {
	a, b := int64(1), int64(2)
	if got := firstI64(nil, &a, &b); got == nil || *got != 1 || got == &a {
		t.Errorf("firstI64 = %v, want a copy of 1", got)
	}
	if got := firstI64(nil, nil); got != nil {
		t.Errorf("firstI64(nil, nil) = %v, want nil", *got)
	}
	x, y := int32(7), int32(8)
	if got := firstI32(nil, &x, &y); got == nil || *got != 7 || got == &x {
		t.Errorf("firstI32 = %v, want a copy of 7", got)
	}
	if got := firstI32(); got != nil {
		t.Errorf("firstI32() = %v, want nil", *got)
	}
}

func renderedPair(t *testing.T) (*batchv1.CronJob, *batchv1.CronJob) {
	t.Helper()
	hk := &hivev1.HiveHousekeeping{}
	j := hivev1.HousekeepingJob{Name: "hive-x", Schedule: "* * * * *", Script: "x.sh"}
	return Render(hk, j), Render(hk, j)
}

func TestDiffInSyncIsEmpty(t *testing.T) {
	want, live := renderedPair(t)
	live.Labels["extra"] = "fine"
	if d := Diff(want, live); len(d) != 0 {
		t.Fatalf("diff = %v, want none (extra live labels are not drift)", d)
	}
}

func TestDiffMissingLabelIsDrift(t *testing.T) {
	want, live := renderedPair(t)
	delete(live.Labels, "app.kubernetes.io/name")
	d := Diff(want, live)
	if want := []string{"metadata.labels.app.kubernetes.io/name"}; !reflect.DeepEqual(d, want) {
		t.Fatalf("diff = %v, want %v", d, want)
	}
}

// Only containers are compared by index; any other list is compared whole,
// so the drift is named at the list, not at an element.
func TestDiffListsAreComparedWhole(t *testing.T) {
	want, live := renderedPair(t)
	ps := &live.Spec.JobTemplate.Spec.Template.Spec
	ps.Volumes[0].ConfigMap.Name = "other-scripts"
	ps.Containers[0].Env = []corev1.EnvVar{{Name: "A", Value: "1"}}
	d := Diff(want, live)
	exp := []string{
		"spec.jobTemplate.spec.template.spec.containers[0].env",
		"spec.jobTemplate.spec.template.spec.volumes",
	}
	if !reflect.DeepEqual(d, exp) {
		t.Fatalf("diff = %v, want %v", d, exp)
	}
}

// A different number of containers cannot be matched by index, so the drift
// is named at the containers list.
func TestDiffContainerCountMismatch(t *testing.T) {
	want, live := renderedPair(t)
	ps := &live.Spec.JobTemplate.Spec.Template.Spec
	ps.Containers = append(ps.Containers, corev1.Container{Name: "sidecar"})
	d := Diff(want, live)
	if exp := []string{"spec.jobTemplate.spec.template.spec.containers"}; !reflect.DeepEqual(d, exp) {
		t.Fatalf("diff = %v, want %v", d, exp)
	}
}

// A field the render leaves unset but live has set (a hand-added field) is
// drift, as is the reverse.
func TestDiffFieldSetOnOneSideOnly(t *testing.T) {
	want, live := renderedPair(t)
	live.Spec.JobTemplate.Spec.ActiveDeadlineSeconds = i64(60)
	if d, exp := Diff(want, live), []string{"spec.jobTemplate.spec.activeDeadlineSeconds"}; !reflect.DeepEqual(d, exp) {
		t.Fatalf("live-only: diff = %v, want %v", d, exp)
	}
	if d, exp := Diff(live, want), []string{"spec.jobTemplate.spec.activeDeadlineSeconds"}; !reflect.DeepEqual(d, exp) {
		t.Fatalf("render-only: diff = %v, want %v", d, exp)
	}
}

func TestScriptHash(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", "e3b0c44298fc"},
		{"abc", "ba7816bf8f01"},
	} {
		if got := ScriptHash(c.in); got != c.want {
			t.Errorf("ScriptHash(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if ScriptHash("a") == ScriptHash("b") {
		t.Error("different scripts hash alike")
	}
}
