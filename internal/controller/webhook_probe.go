package controller

import (
	"context"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WebhookState is what webhookReadiness concludes about an admission webhook.
type WebhookState string

const (
	// WebhookReady: every webhook points at a Service with a ready endpoint.
	WebhookReady WebhookState = "Ready"
	// WebhookNoEndpoints: a webhook's Service has no ready endpoint.
	WebhookNoEndpoints WebhookState = "NoEndpoints"
	// WebhookMissing: the ValidatingWebhookConfiguration does not exist.
	WebhookMissing WebhookState = "Missing"
	// WebhookUnreadable: the configuration cannot be judged, for example it
	// lists no webhooks or a webhook uses a URL instead of a Service.
	WebhookUnreadable WebhookState = "Unreadable"
)

// WebhookReadiness is the result of probing one ValidatingWebhookConfiguration.
type WebhookReadiness struct {
	State WebhookState
	// FailurePolicy is the policy of the first webhook that is not ready.
	// Empty when State is Ready, Missing or Unreadable without a webhook.
	// "Fail" blocks admission while the webhook is down; "Ignore" admits.
	FailurePolicy admissionregistrationv1.FailurePolicyType
	// Detail is a short human-readable reason for the condition message.
	Detail string
}

// webhookReadiness decides whether the admission webhooks in vwc can be
// reached, from the EndpointSlices of the Services they point at. It does no
// I/O: the caller lists the slices. A nil vwc means the object was not found.
// Slices of other Services are ignored, matched on the
// kubernetes.io/service-name label and the slice namespace.
func webhookReadiness(vwc *admissionregistrationv1.ValidatingWebhookConfiguration, slices []discoveryv1.EndpointSlice) WebhookReadiness {
	if vwc == nil {
		return WebhookReadiness{State: WebhookMissing, Detail: "ValidatingWebhookConfiguration not found"}
	}
	if len(vwc.Webhooks) == 0 {
		return WebhookReadiness{State: WebhookUnreadable, Detail: fmt.Sprintf("%s lists no webhooks", vwc.Name)}
	}
	for _, wh := range vwc.Webhooks {
		svc := wh.ClientConfig.Service
		if svc == nil {
			return WebhookReadiness{State: WebhookUnreadable, Detail: fmt.Sprintf("webhook %s uses a URL, not a Service", wh.Name)}
		}
		if !hasReadyEndpoint(svc.Namespace, svc.Name, slices) {
			policy := admissionregistrationv1.Fail
			if wh.FailurePolicy != nil {
				policy = *wh.FailurePolicy
			}
			return WebhookReadiness{
				State:         WebhookNoEndpoints,
				FailurePolicy: policy,
				Detail:        fmt.Sprintf("webhook %s: Service %s/%s has no ready endpoint", wh.Name, svc.Namespace, svc.Name),
			}
		}
	}
	return WebhookReadiness{State: WebhookReady}
}

// hasReadyEndpoint reports whether any slice of the Service has an endpoint
// that is not marked unready. A nil Ready condition means ready, per the
// EndpointSlice API.
func hasReadyEndpoint(namespace, service string, slices []discoveryv1.EndpointSlice) bool {
	for _, s := range slices {
		if s.Namespace != namespace || s.Labels[discoveryv1.LabelServiceName] != service {
			continue
		}
		for _, ep := range s.Endpoints {
			if ep.Conditions.Ready == nil || *ep.Conditions.Ready {
				return true
			}
		}
	}
	return false
}

// probeKyvernoWebhook reads the configured ValidatingWebhookConfiguration and
// the EndpointSlices in the Kyverno namespace, uncached, and judges them with
// webhookReadiness. A configuration that does not exist is a result (Missing);
// any other read error is returned and says nothing about Kyverno.
func (r *ServiceDeploymentReconciler) probeKyvernoWebhook(ctx context.Context) (WebhookReadiness, error) {
	var vwc *admissionregistrationv1.ValidatingWebhookConfiguration
	got := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	switch err := r.reader().Get(ctx, types.NamespacedName{Name: r.KyvernoWebhookConfig}, got); {
	case err == nil:
		vwc = got
	case !apierrors.IsNotFound(err):
		return WebhookReadiness{}, fmt.Errorf("read ValidatingWebhookConfiguration %s: %w", r.KyvernoWebhookConfig, err)
	}
	if vwc == nil {
		res := webhookReadiness(nil, nil)
		res.Detail = fmt.Sprintf("ValidatingWebhookConfiguration %s not found (check -kyverno-webhook-config, or Kyverno has not created it yet)", r.KyvernoWebhookConfig)
		return res, nil
	}
	var slices discoveryv1.EndpointSliceList
	if err := r.reader().List(ctx, &slices, client.InNamespace(r.KyvernoNamespace)); err != nil {
		return WebhookReadiness{}, fmt.Errorf("list EndpointSlices in %s: %w", r.KyvernoNamespace, err)
	}
	return webhookReadiness(vwc, slices.Items), nil
}

// webhookConsequence says what a down webhook means for pod admission.
func webhookConsequence(w WebhookReadiness) string {
	switch {
	case w.State == WebhookMissing:
		return "no admission webhook is registered, so the policy is not enforced"
	case w.FailurePolicy == admissionregistrationv1.Ignore:
		return "failurePolicy is Ignore, so pods are admitted without the policy until it returns"
	default:
		return "failurePolicy is Fail, so pods the policy covers are rejected until it returns"
	}
}
