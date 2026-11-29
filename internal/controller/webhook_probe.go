package controller

import (
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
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
