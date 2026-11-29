package controller

import (
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func vwcFor(policy *admissionregistrationv1.FailurePolicyType, services ...string) *admissionregistrationv1.ValidatingWebhookConfiguration {
	vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "kyverno-resource-validating-webhook-cfg"}}
	for i, s := range services {
		vwc.Webhooks = append(vwc.Webhooks, admissionregistrationv1.ValidatingWebhook{
			Name:          []string{"a.example", "b.example"}[i],
			FailurePolicy: policy,
			ClientConfig:  admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{Namespace: "kyverno", Name: s}},
		})
	}
	return vwc
}

func sliceFor(ns, svc string, ready ...*bool) discoveryv1.EndpointSlice {
	s := discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: svc + "-abc", Labels: map[string]string{discoveryv1.LabelServiceName: svc}}}
	for _, r := range ready {
		s.Endpoints = append(s.Endpoints, discoveryv1.Endpoint{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: r}})
	}
	return s
}

func TestWebhookReadiness(t *testing.T) {
	yes, no := true, false
	ignore := admissionregistrationv1.Ignore
	cases := []struct {
		name       string
		vwc        *admissionregistrationv1.ValidatingWebhookConfiguration
		slices     []discoveryv1.EndpointSlice
		wantState  WebhookState
		wantPolicy admissionregistrationv1.FailurePolicyType
	}{
		{"missing configuration", nil, nil, WebhookMissing, ""},
		{"no webhooks listed", &admissionregistrationv1.ValidatingWebhookConfiguration{}, nil, WebhookUnreadable, ""},
		{"URL webhook", &admissionregistrationv1.ValidatingWebhookConfiguration{Webhooks: []admissionregistrationv1.ValidatingWebhook{{Name: "u.example", ClientConfig: admissionregistrationv1.WebhookClientConfig{}}}}, nil, WebhookUnreadable, ""},
		{"ready endpoint", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "kyverno-svc", &yes)}, WebhookReady, ""},
		{"nil Ready condition counts as ready", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "kyverno-svc", nil)}, WebhookReady, ""},
		{"no slices, default policy is Fail", vwcFor(nil, "kyverno-svc"), nil, WebhookNoEndpoints, admissionregistrationv1.Fail},
		{"only unready endpoints", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "kyverno-svc", &no, &no)}, WebhookNoEndpoints, admissionregistrationv1.Fail},
		{"one unready, one ready", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "kyverno-svc", &no, &yes)}, WebhookReady, ""},
		{"Ignore policy is reported", vwcFor(&ignore, "kyverno-svc"), nil, WebhookNoEndpoints, admissionregistrationv1.Ignore},
		{"slice of another Service is ignored", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "other-svc", &yes)}, WebhookNoEndpoints, admissionregistrationv1.Fail},
		{"slice in another namespace is ignored", vwcFor(nil, "kyverno-svc"), []discoveryv1.EndpointSlice{sliceFor("default", "kyverno-svc", &yes)}, WebhookNoEndpoints, admissionregistrationv1.Fail},
		{"second webhook's Service is down", vwcFor(nil, "kyverno-svc", "kyverno-cleanup"), []discoveryv1.EndpointSlice{sliceFor("kyverno", "kyverno-svc", &yes)}, WebhookNoEndpoints, admissionregistrationv1.Fail},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := webhookReadiness(c.vwc, c.slices)
			if got.State != c.wantState || got.FailurePolicy != c.wantPolicy {
				t.Fatalf("got state=%s policy=%q (%s), want state=%s policy=%q", got.State, got.FailurePolicy, got.Detail, c.wantState, c.wantPolicy)
			}
			if got.State != WebhookReady && got.Detail == "" {
				t.Fatal("a non-ready result must explain itself")
			}
		})
	}
}
