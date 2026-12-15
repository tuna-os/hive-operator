package hiveclient

import (
	"context"
	"errors"
	"strings"
	"testing"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// TestSecret covers the three outcomes callers branch on: the key is returned
// verbatim, a missing key names the secret and key, and a missing secret
// surfaces the API error untouched.
func TestSecret(t *testing.T) {
	cs := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "hive", Name: "dash"},
		Data:       map[string][]byte{"token": []byte("s3cret")},
	})
	c := New(cs, nil)

	got, err := c.Secret(context.Background(), "hive", "dash", "token")
	if err != nil || got != "s3cret" {
		t.Fatalf("Secret = %q, %v; want s3cret, nil", got, err)
	}

	_, err = c.Secret(context.Background(), "hive", "dash", "nope")
	if err == nil || !strings.Contains(err.Error(), "hive/dash") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("missing key error = %v; want it to name hive/dash and nope", err)
	}

	if _, err = c.Secret(context.Background(), "hive", "absent", "token"); err == nil {
		t.Fatal("missing secret returned no error")
	}
}

// TestScale pins that Scale reads the scale subresource, rewrites only the
// replica count and writes it back, and that a failure at either step is
// returned instead of being swallowed.
func TestScale(t *testing.T) {
	scaleFor := func(replicas int32) *autoscalingv1.Scale {
		return &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Namespace: "hive", Name: "contrib"},
			Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
		}
	}

	t.Run("updates replicas", func(t *testing.T) {
		cs := fake.NewClientset()
		var updated *autoscalingv1.Scale
		cs.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.GetSubresource() != "scale" {
				return false, nil, nil
			}
			return true, scaleFor(1), nil
		})
		cs.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if a.GetSubresource() != "scale" {
				return false, nil, nil
			}
			updated = a.(k8stesting.UpdateAction).GetObject().(*autoscalingv1.Scale)
			return true, updated, nil
		})

		if err := New(cs, nil).Scale(context.Background(), "hive", "contrib", 0); err != nil {
			t.Fatalf("Scale: %v", err)
		}
		if updated == nil || updated.Spec.Replicas != 0 || updated.Name != "contrib" {
			t.Fatalf("updated scale = %+v; want contrib at 0 replicas", updated)
		}
	})

	t.Run("get error is returned and nothing is written", func(t *testing.T) {
		cs := fake.NewClientset()
		wrote := false
		cs.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("get boom")
		})
		cs.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			wrote = true
			return true, nil, nil
		})

		err := New(cs, nil).Scale(context.Background(), "hive", "contrib", 2)
		if err == nil || !strings.Contains(err.Error(), "get boom") {
			t.Fatalf("Scale error = %v; want get boom", err)
		}
		if wrote {
			t.Fatal("Scale wrote after a failed read")
		}
	})

	t.Run("update error is returned", func(t *testing.T) {
		cs := fake.NewClientset()
		cs.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, scaleFor(1), nil
		})
		cs.PrependReactor("update", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("update boom")
		})

		err := New(cs, nil).Scale(context.Background(), "hive", "contrib", 3)
		if err == nil || !strings.Contains(err.Error(), "update boom") {
			t.Fatalf("Scale error = %v; want update boom", err)
		}
	})
}
