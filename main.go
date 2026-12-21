// idp-operator: one ServiceDeployment manifest provisions the golden path —
// namespace, SLO baseline, disruption budget, policy, and ArgoCD delivery.
package main

import (
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	idpv1alpha1 "github.com/JIUNG9/idp-operator/api/v1alpha1"
	"github.com/JIUNG9/idp-operator/internal/budget"
	"github.com/JIUNG9/idp-operator/internal/controller"
)

func main() {
	// Cluster-level configuration. The ingress topology and the signing
	// identity are properties of the platform, so they are set once here
	// rather than repeated in every team's ServiceDeployment.
	var (
		cosignKeyFile     = flag.String("cosign-key-file", "", "path to a PEM public key (typically a mounted Secret) that container images must be signed with")
		cosignIssuer      = flag.String("cosign-issuer", "", "OIDC issuer for keyless (Fulcio) image verification")
		cosignSubject     = flag.String("cosign-subject", "", "OIDC subject for keyless (Fulcio) image verification")
		imageReferences   = flag.String("verify-image-references", "*", "comma-separated image globs that signature verification applies to")
		requireDigests    = flag.Bool("require-image-digests", false, "reject images referenced by tag; a verified tag can be moved afterwards, so this is what makes verification hold. Enable once your pipeline pins digests")
		ingressNamespaces = flag.String("allow-ingress-from-namespaces", "", "comma-separated namespaces allowed to reach services, e.g. the ingress controller's")
		ingressCIDRs      = flag.String("allow-ingress-from-cidrs", "", "comma-separated CIDRs allowed to reach services, for load balancers that target pod IPs directly")

		enforceEgress = flag.Bool("enforce-egress", false, "turn spec.network.allowEgressTo into a NetworkPolicy that drops all other egress (same namespace and DNS stay open). A service that has not declared a dependency loses access to it, so have teams declare first. Needs a CNI that enforces NetworkPolicy")
		dnsNamespace  = flag.String("dns-namespace", controller.DefaultDNSNamespace, "namespace where cluster DNS runs. Only used with -enforce-egress, whose policy admits port 53 to it; set it when DNS is not in kube-system (OpenShift: openshift-dns)")

		allowedProjects      = flag.String("allowed-projects", "", "comma-separated ArgoCD AppProjects a ServiceDeployment may name in spec.gitops.project. The operator writes Applications with its own privileges, so list only projects every team may use. Empty rejects every ServiceDeployment")
		nsEnvironments       = flag.String("namespace-environments", "", "comma-separated namespace=environment pairs (prod, staging or dev). A ServiceDeployment in a listed namespace is gated as that environment whatever its spec.environment says, so a team cannot relabel prod as dev. Unlisted namespaces keep the spec value")
		kyvernoWebhookConfig = flag.String("kyverno-webhook-config", "", "name of Kyverno's ValidatingWebhookConfiguration, e.g. kyverno-resource-validating-webhook-cfg on Kyverno v1.13. When set, AdmissionPolicyReady goes False if the webhook's Service has no ready endpoint. Empty (default) does not probe the webhook")
		kyvernoNamespace     = flag.String("kyverno-namespace", "kyverno", "namespace of Kyverno's admission Service, where its EndpointSlices are listed. Only used with -kyverno-webhook-config")
		argocdNamespace      = flag.String("argocd-namespace", controller.ArgoCDNamespace, "namespace where ArgoCD Applications are written")

		prometheusURL   = flag.String("prometheus-url", "", "Prometheus base URL for error-budget readings. Empty means delivery is not budget-gated at all")
		burnQuery       = flag.String("burn-query", "", "Go template for the instant query returning a service's error ratio; {{.Namespace}}, {{.Name}} and {{.Window}} are substituted. Defaults to an http_requests_total query")
		burnTimeout     = flag.Duration("burn-query-timeout", 10*time.Second, "how long to wait for a burn reading before failing closed")
		staticBudget    = flag.Float64("static-budget", -1, "fixed error budget fraction in [0,1] instead of querying Prometheus. For demos and testing only")
		leaderElect     = flag.Bool("leader-elect", false, "elect a leader through a coordination.k8s.io Lease so only one replica reconciles. Enable it whenever replicas > 1; config/manager/manager.yaml sets it")
		metricsAddr     = flag.String("metrics-bind-address", ":8080", "address the Prometheus metrics endpoint listens on; \"0\" disables it. Plain HTTP, so restrict it with a NetworkPolicy")
		healthProbeAddr = flag.String("health-probe-bind-address", ":8081", "address the /healthz and /readyz endpoints listen on; \"0\" disables them")
		reevalInterval  = flag.Duration("budget-reevaluation-interval", 5*time.Minute, "how stale a budget reading may get before it is taken again. Also paces the anti-flapping rule, which counts readings, not reconciles")
	)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseDevMode(false)))
	setupLog := ctrl.Log.WithName("setup")

	// Fail fast on a half-configured trust root. Every one of these would
	// otherwise start cleanly and verify against the wrong thing, or against
	// nothing at all, which is the failure you least want to discover from a
	// running cluster.
	switch {
	case *cosignKeyFile != "" && (*cosignIssuer != "" || *cosignSubject != ""):
		setupLog.Error(nil, "set either -cosign-key-file or -cosign-issuer with -cosign-subject, not both: "+
			"a key and a keyless identity are two different trust roots")
		os.Exit(1)
	case (*cosignIssuer == "") != (*cosignSubject == ""):
		setupLog.Error(nil, "keyless verification needs both -cosign-issuer and -cosign-subject; "+
			"with only one, images would silently not be verified at all")
		os.Exit(1)
	}

	if *cosignIssuer != "" {
		if err := validateCosignIssuer(*cosignIssuer); err != nil {
			setupLog.Error(err, "invalid flag")
			os.Exit(1)
		}
	}

	policyConfig := controller.PolicyConfig{
		CosignIssuer:        *cosignIssuer,
		CosignSubject:       *cosignSubject,
		ImageReferences:     splitList(*imageReferences),
		RequireImageDigests: *requireDigests,
	}
	if *cosignKeyFile != "" {
		// Read once at startup: rotating the key means restarting the
		// operator, and that restart re-reconciles every service anyway.
		key, err := os.ReadFile(*cosignKeyFile)
		if err != nil {
			setupLog.Error(err, "unable to read cosign key file", "path", *cosignKeyFile)
			os.Exit(1)
		}
		if err := validateCosignKey(key); err != nil {
			setupLog.Error(err, "invalid cosign key file", "path", *cosignKeyFile)
			os.Exit(1)
		}
		policyConfig.CosignPublicKey = string(key)
	}
	if !policyConfig.ImageVerificationConfigured() {
		setupLog.Info("no signing identity configured; image signatures will NOT be verified " +
			"(set -cosign-key-file, or -cosign-issuer with -cosign-subject)")
		if *requireDigests {
			// The digest requirement lives inside the verification rule, so
			// without a signing identity there is no rule to carry it.
			setupLog.Info("-require-image-digests has no effect without a signing identity")
		}
	}

	if err := validateStaticBudget(*staticBudget); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}

	if err := validatePositiveDuration("-burn-query-timeout", *burnTimeout); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}
	if err := validatePositiveDuration("-budget-reevaluation-interval", *reevalInterval); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}

	// The burn source. Without one, nothing is budget-gated and the status
	// says so on every service rather than implying a gate that isn't there.
	var burnSource budget.Source
	switch {
	case *prometheusURL != "" && *staticBudget >= 0:
		setupLog.Error(nil, "set either -prometheus-url or -static-budget, not both")
		os.Exit(1)
	case *prometheusURL != "":
		src, err := budget.NewPrometheusSource(*prometheusURL, *burnQuery, *burnTimeout)
		if err != nil {
			setupLog.Error(err, "unable to build the burn source")
			os.Exit(1)
		}
		burnSource = src
	case *staticBudget >= 0:
		setupLog.Info("using a STATIC error budget; delivery gating will not reflect real burn",
			"budget", *staticBudget)
		burnSource = budget.StaticSource{Value: *staticBudget}
	default:
		setupLog.Info("no burn source configured; delivery is not budget-gated " +
			"(set -prometheus-url to enable it)")
	}

	if err := validateResourceNameList("-allowed-projects", splitList(*allowedProjects)); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}
	if len(splitList(*allowedProjects)) == 0 {
		setupLog.Info("no -allowed-projects set; every ServiceDeployment will be rejected until one is listed")
	}

	if errs := validation.IsDNS1123Label(*dnsNamespace); len(errs) > 0 {
		setupLog.Error(nil, "invalid -dns-namespace", "value", *dnsNamespace, "reason", strings.Join(errs, "; "))
		os.Exit(1)
	}

	if errs := validation.IsDNS1123Label(*kyvernoNamespace); len(errs) > 0 {
		setupLog.Error(nil, "invalid -kyverno-namespace", "value", *kyvernoNamespace, "reason", strings.Join(errs, "; "))
		os.Exit(1)
	}

	if err := validateKyvernoWebhookConfig(*kyvernoWebhookConfig); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}

	if err := validateNamespaceList("-argocd-namespace", []string{*argocdNamespace}); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}
	if err := validateNamespaceList("-allow-ingress-from-namespaces", splitList(*ingressNamespaces)); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}
	if err := validateCIDRList("-allow-ingress-from-cidrs", splitList(*ingressCIDRs)); err != nil {
		setupLog.Error(err, "invalid flag")
		os.Exit(1)
	}

	namespaceEnvironments, err := controller.ParseNamespaceEnvironments(*nsEnvironments)
	if err != nil {
		setupLog.Error(err, "invalid -namespace-environments")
		os.Exit(1)
	}

	scheme := clientgoscheme.Scheme
	if err := idpv1alpha1.AddToScheme(scheme); err != nil {
		setupLog.Error(err, "unable to register API types")
		os.Exit(1)
	}

	// The drift watches are label-mapped, so the cache only needs the
	// objects this operator stamped — not every ConfigMap in the cluster.
	managed := labels.SelectorFromSet(labels.Set{controller.LabelManagedBy: controller.ManagedByValue})
	opts := managerOptions(*leaderElect, *metricsAddr, *healthProbeAddr)
	opts.Scheme = scheme
	opts.Cache = cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Namespace{}:             {Label: managed},
			&corev1.ConfigMap{}:             {Label: managed},
			&policyv1.PodDisruptionBudget{}: {Label: managed},
			&networkingv1.NetworkPolicy{}:   {Label: managed},
			// Not label-filtered: a team's workloads carry none of our
			// labels. The transform keeps the cached copy to the pod-template
			// labels the workload watch compares.
			&appsv1.Deployment{}:  {Transform: controller.TrimWorkload},
			&appsv1.StatefulSet{}: {Transform: controller.TrimWorkload},
		},
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), opts)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	// Reader bypasses the filtered cache: the namespace-ownership guard must
	// see namespaces this operator does NOT manage.
	if err := (&controller.ServiceDeploymentReconciler{
		Client: mgr.GetClient(),
		Reader: mgr.GetAPIReader(),
		Network: controller.NetworkConfig{
			AllowIngressFromNamespaces: splitList(*ingressNamespaces),
			AllowIngressFromCIDRs:      splitList(*ingressCIDRs),
			DNSNamespace:               *dnsNamespace,
		},
		EnforceEgress:         *enforceEgress,
		AllowedProjects:       splitList(*allowedProjects),
		ArgoCDNamespace:       *argocdNamespace,
		NamespaceEnvironments: namespaceEnvironments,
		Policy:                policyConfig,
		BurnSource:            burnSource,
		ReevaluationInterval:  *reevalInterval,
		KyvernoWebhookConfig:  *kyvernoWebhookConfig,
		KyvernoNamespace:      *kyvernoNamespace,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ServiceDeployment")
		os.Exit(1)
	}

	// healthz means the process is alive. readyz also passes only while the
	// manager is serving; with leader election on, a
	// standby replica is still ready, because readiness must not depend on
	// holding the lease.
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up the health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up the ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "manager exited")
		os.Exit(1)
	}
}

// managerOptions holds the process-level wiring that does not depend on the
// cluster: leader election, metrics and probe endpoints.
func managerOptions(leaderElect bool, metricsAddr, healthProbeAddr string) ctrl.Options {
	return ctrl.Options{
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: healthProbeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "idp-operator.idp.jiung9.github.io",
		// Release the Lease on a clean shutdown so a rolling update does not
		// wait out the lease duration before the new pod reconciles.
		LeaderElectionReleaseOnCancel: true,
	}
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// validateNamespaceList rejects a value that is not a namespace name. A bad
// -argocd-namespace would fail every Application write, and a bad ingress
// namespace would produce a NetworkPolicy selector the API server refuses.
func validateNamespaceList(flagName string, namespaces []string) error {
	for _, ns := range namespaces {
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return fmt.Errorf("%s: %q is not a namespace name: %s", flagName, ns, strings.Join(errs, "; "))
		}
	}
	return nil
}

// validateResourceNameList rejects a value that is not a Kubernetes resource
// name (a DNS-1123 subdomain, which is what an AppProject name is). ArgoCD
// refuses an Application that names such a project, so without this check the
// operator starts and every ServiceDeployment for it fails at reconcile.
func validateResourceNameList(flagName string, names []string) error {
	for _, n := range names {
		if errs := validation.IsDNS1123Subdomain(n); len(errs) > 0 {
			return fmt.Errorf("%s: %q is not a resource name: %s", flagName, n, strings.Join(errs, "; "))
		}
	}
	return nil
}

// validateKyvernoWebhookConfig accepts empty (the probe is off) or one
// resource name. A value no object can have, such as one with a space or a
// capital, would start the operator and then report the webhook as missing on
// every service.
func validateKyvernoWebhookConfig(name string) error {
	if name == "" {
		return nil
	}
	return validateResourceNameList("-kyverno-webhook-config", []string{name})
}

// validateCIDRList rejects a value net.ParseCIDR cannot read, such as an
// address without a prefix length. The API server refuses a NetworkPolicy
// with such an ipBlock, so without this every service would degrade on
// NetworkPolicyReady instead of the operator failing at start.
func validateCIDRList(flagName string, cidrs []string) error {
	for _, c := range cidrs {
		if _, _, err := net.ParseCIDR(c); err != nil {
			return fmt.Errorf("%s: %q is not a CIDR such as 10.0.0.0/8: %w", flagName, c, err)
		}
	}
	return nil
}

// validateStaticBudget accepts -1 (unset) or a fraction in [0,1]. Any other
// value used to start the operator and then fail every budget read:
// StaticSource.Remaining rejects values above 1, so every service failed
// closed, and a value below 0 other than -1 was silently read as "unset".
func validateStaticBudget(v float64) error {
	if v == -1 || (v >= 0 && v <= 1) {
		return nil
	}
	return fmt.Errorf("-static-budget: %v is outside [0,1]; leave it at -1 to turn it off", v)
}

// validatePositiveDuration rejects zero and negative durations. For
// -burn-query-timeout, 0 makes http.Client wait forever, so one hung
// Prometheus would stall every reconcile and the fail-closed hold would never
// start. For -budget-reevaluation-interval, a value <= 0 was silently replaced
// by the 5m default.
func validatePositiveDuration(name string, d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("%s: %v must be greater than 0", name, d)
	}
	return nil
}

// validateCosignKey requires the -cosign-key-file content to be a PEM public
// key. An empty file (an empty Secret key, a failed mount) left
// CosignPublicKey empty, so ImageVerificationConfigured was false and the
// operator started with image verification silently off, with only an info
// line. A file that is not a public key would be written into the Kyverno
// policy and fail there instead of at start.
func validateCosignKey(data []byte) error {
	block, _ := pem.Decode(data)
	if block == nil {
		return fmt.Errorf("no PEM block found (file is empty or not PEM)")
	}
	if block.Type != "PUBLIC KEY" {
		return fmt.Errorf("PEM block is %q, want a \"PUBLIC KEY\" block", block.Type)
	}
	if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
		return fmt.Errorf("not a valid public key: %w", err)
	}
	return nil
}

// validateCosignIssuer requires -cosign-issuer to be an https URL with a host,
// such as https://token.actions.githubusercontent.com. Fulcio records the
// issuer in the certificate as that URL and Kyverno compares it as a string,
// so a bare hostname can never match: every image would fail verification and
// admission would reject the team's pods, while the operator itself looked
// healthy.
func validateCosignIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil {
		return fmt.Errorf("-cosign-issuer: %q is not a URL: %w", issuer, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("-cosign-issuer: %q must be an https:// URL with a host, for example https://token.actions.githubusercontent.com", issuer)
	}
	return nil
}
