package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const testWebhookConfig = "kyverno-resource-validating-webhook-cfg"

// reconcileWithWebhook reconciles a service with the webhook probe on and the
// given cluster objects present. It returns the AdmissionPolicyReady and Ready
// conditions and the requeue delay of the last reconcile.
func reconcileWithWebhook(t *testing.T, tune func(*ServiceDeploymentReconciler), objs ...client.Object) (admission, ready *metav1.Condition, requeue int64) {
	t.Helper()
	sd := valid()
	extra := append([]client.Object{deploymentWithPodLabels("api", map[string]string{LabelName: "orders-api"})}, objs...)
	c, r, req := newFixtureOpts(t, sd, kyvernoMapper(), func(r *ServiceDeploymentReconciler) {
		r.KyvernoWebhookConfig = testWebhookConfig
		r.KyvernoNamespace = "kyverno"
		if tune != nil {
			tune(r)
		}
	}, extra...)
	res, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got := getSD(t, c, sd.Name, sd.Namespace)
	return apimeta.FindStatusCondition(got.Status.Conditions, CondAdmissionPolicyReady),
		apimeta.FindStatusCondition(got.Status.Conditions, CondReady),
		int64(res.RequeueAfter)
}

func TestWebhookProbeReadyWhenEndpointsExist(t *testing.T) {
	up := true
	admission, ready, requeue := reconcileWithWebhook(t, nil,
		vwcFor(nil, "kyverno-svc"), ptrSlice(sliceFor("kyverno", "kyverno-svc", &up)))
	if admission == nil || admission.Status != metav1.ConditionTrue || !strings.Contains(admission.Message, "has ready endpoints") {
		t.Fatalf("want True with the probe result in the message: %+v", admission)
	}
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("Ready must stay True: %+v", ready)
	}
	// Neither object is watched, so the probe has to come back on a timer.
	if requeue <= 0 || requeue > int64(WebhookRecheckInterval) {
		t.Fatalf("probe must schedule a re-check within %v, got %v", WebhookRecheckInterval, requeue)
	}
}

func TestWebhookProbeDegradesWhenNoEndpointFailPolicy(t *testing.T) {
	down := false
	fail := admissionregistrationv1.Fail
	admission, ready, _ := reconcileWithWebhook(t, nil,
		vwcFor(&fail, "kyverno-svc"), ptrSlice(sliceFor("kyverno", "kyverno-svc", &down)))
	if admission == nil || admission.Status != metav1.ConditionFalse || admission.Reason != "KyvernoWebhookUnavailable" {
		t.Fatalf("want False/KyvernoWebhookUnavailable: %+v", admission)
	}
	if !strings.Contains(admission.Message, "kyverno/kyverno-svc has no ready endpoint") || !strings.Contains(admission.Message, "rejected") {
		t.Fatalf("message must name the Service and the Fail consequence: %q", admission.Message)
	}
	if ready == nil || ready.Status != metav1.ConditionFalse {
		t.Fatalf("Ready must be False while the webhook is down: %+v", ready)
	}
}

func TestWebhookProbeIgnorePolicySaysPodsAreAdmitted(t *testing.T) {
	ignore := admissionregistrationv1.Ignore
	admission, _, _ := reconcileWithWebhook(t, nil, vwcFor(&ignore, "kyverno-svc"))
	if admission == nil || admission.Reason != "KyvernoWebhookUnavailable" {
		t.Fatalf("a down webhook degrades under Ignore too: %+v", admission)
	}
	if !strings.Contains(admission.Message, "admitted without the policy") {
		t.Fatalf("Ignore must say pods are admitted unchecked: %q", admission.Message)
	}
}

func TestWebhookProbeDegradesWhenConfigurationIsMissing(t *testing.T) {
	admission, ready, _ := reconcileWithWebhook(t, nil)
	if admission == nil || admission.Reason != "KyvernoWebhookUnavailable" || admission.Status != metav1.ConditionFalse {
		t.Fatalf("want False/KyvernoWebhookUnavailable: %+v", admission)
	}
	if !strings.Contains(admission.Message, testWebhookConfig+" not found") || !strings.Contains(admission.Message, "not enforced") {
		t.Fatalf("message must name the missing configuration: %q", admission.Message)
	}
	if ready == nil || ready.Status != metav1.ConditionFalse {
		t.Fatalf("Ready must be False: %+v", ready)
	}
}

func TestWebhookProbeIgnoresEndpointsOfOtherServices(t *testing.T) {
	up := true
	admission, _, _ := reconcileWithWebhook(t, nil,
		vwcFor(nil, "kyverno-svc"), ptrSlice(sliceFor("kyverno", "other-svc", &up)))
	if admission == nil || admission.Reason != "KyvernoWebhookUnavailable" {
		t.Fatalf("a ready endpoint of another Service must not count: %+v", admission)
	}
}

func TestWebhookProbeUnreadableConfigurationIsNotAFailure(t *testing.T) {
	url := "https://kyverno.example.invalid/validate"
	vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: testWebhookConfig},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{{
			Name:         "a.example",
			ClientConfig: admissionregistrationv1.WebhookClientConfig{URL: &url},
		}},
	}
	admission, ready, _ := reconcileWithWebhook(t, nil, vwc)
	if admission == nil || admission.Status != metav1.ConditionTrue || !strings.Contains(admission.Message, "admission webhook not probed: webhook a.example uses a URL") {
		t.Fatalf("an unjudgeable webhook reads True and says it was not probed: %+v", admission)
	}
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("Ready must not flap on a webhook the operator cannot judge: %+v", ready)
	}
}

func TestWebhookProbeReadErrorIsNotAFailure(t *testing.T) {
	// A forbidden or unavailable API says nothing about Kyverno.
	admission, ready, requeue := reconcileWithWebhook(t, func(r *ServiceDeploymentReconciler) {
		r.Reader = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, ok := obj.(*admissionregistrationv1.ValidatingWebhookConfiguration); ok {
					return errors.New("forbidden")
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		})
	})
	if admission == nil || admission.Status != metav1.ConditionTrue || !strings.Contains(admission.Message, "admission webhook not probed: read ValidatingWebhookConfiguration") {
		t.Fatalf("a read error reads True and says so: %+v", admission)
	}
	if ready == nil || ready.Status != metav1.ConditionTrue {
		t.Fatalf("Ready must stay True: %+v", ready)
	}
	if requeue <= 0 {
		t.Fatal("a failed probe must be retried on the timer")
	}
}

func TestWebhookProbeOffByDefault(t *testing.T) {
	admission, _, _ := reconcileWithWebhook(t, func(r *ServiceDeploymentReconciler) { r.KyvernoWebhookConfig = "" })
	if admission == nil || admission.Status != metav1.ConditionTrue || !strings.Contains(admission.Message, "does not probe Kyverno's admission webhook") {
		t.Fatalf("with no -kyverno-webhook-config the message keeps saying the webhook is not probed: %+v", admission)
	}
}

func ptrSlice(s discoveryv1.EndpointSlice) *discoveryv1.EndpointSlice { return &s }
