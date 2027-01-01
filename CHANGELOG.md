# Changelog

Notable changes per milestone. Versions are `v0.x` while the API is `v1alpha1`
and may still change.

## Unreleased

- Security: Go 1.26.12 (was 1.26.2), `golang.org/x/net` v0.65.0 and `golang.org/x/text` v0.45.0. `govulncheck ./...` reports no vulnerabilities on 2027-01-02. Rebuild the operator image to pick up the fixes.
- A budget just under 25% is reported as 24% in the condition message and `status.budget.remainingPercent`. Before, 0.249 rounded to 25% beside a verdict that applies only below 25%. Verdicts are unchanged.
- `spec.team` must be a valid Kubernetes label value: at most 63 characters, letters, digits, `-`, `_` and `.`, starting and ending with a letter or digit. The CRD and the Backstage form now refuse other values, and the operator reports them as `Invalid`. Before, a value such as `Payments Team` was accepted, although it is stamped as a label on every provisioned object and the API server refuses it there. Apply the new CRD to get the check at admission. The Backstage skeleton now quotes `team`, so a team such as `123` or `true` renders as a string.
- The operator stops at startup when a namespace in `-namespace-environments` is not a DNS-1123 label, for example `Payments=prod`. Before, it started, the entry never matched, and `spec.environment` applied, so a `dev` value there relaxed the budget gate. A well-formed name of a namespace that does not exist is still accepted. Valid values behave as before.
- The operator stops at startup when `-kyverno-webhook-config` is not a Kubernetes resource name (a DNS-1123 subdomain), for example one with a space or a capital. Before, it started, never found the configuration, and set `AdmissionPolicyReady=False/KyvernoWebhookUnavailable` on every service. A well-formed but wrong name is still reported that way. Empty (the default, probe off) and valid names behave as before.
- The operator stops at startup when an entry of `-allowed-projects` is not a Kubernetes resource name (a DNS-1123 subdomain), for example `Team A`. Before, it started, and every ServiceDeployment that named such a project produced an ArgoCD Application that ArgoCD refused.
- The operator stops at startup when `-burn-query` names a template field that does not exist, for example `{{.Namespce}}`. Before, the template parsed, the operator started, and the first reconcile of every service failed to render the query, so every service failed closed. The query is now rendered once against a sample service at startup. The available fields are `.Namespace`, `.Name`, `.AvailabilityTarget` and `.Window`. Valid templates behave as before.
- A `-burn-query` that returns a negative value is now an error, so the service fails closed. Before, the reading was clamped to a full budget (`remaining = 1 - negative/allowed`, capped at 1), so a query with an inverted subtraction reported 100% budget left and let unattended delivery through. A query that returns a ratio in [0,1] behaves as before.
- The operator stops at startup when `-cosign-issuer` is not an `https://` URL with a host. Before, a bare hostname such as `token.actions.githubusercontent.com` started the operator and was written into the Kyverno policy. Fulcio records the issuer as a URL, so such a value can never match and every image would fail verification. This is reasoned from how the issuer is compared; it was not run against a live Kyverno. Valid issuers behave as before.
- The operator stops at startup when `-cosign-key-file` points at an empty file or content that is not a PEM `PUBLIC KEY` block. Before, an empty file (an empty Secret key, a failed mount) left image verification switched off with only an info line, and a file that was not a public key was written into the Kyverno policy and failed there. A valid key file behaves as before.
- The operator stops at startup when `-burn-query-timeout` or `-budget-reevaluation-interval` is zero or negative. Before, `-burn-query-timeout=0` gave the Prometheus client no timeout, so one hung Prometheus would stall reconciles instead of failing closed after the timeout. A zero or negative `-budget-reevaluation-interval` was replaced by the 5m default without a message. Positive values behave as before.
- The operator stops at startup when `-prometheus-url` is not an `http://` or `https://` URL with a host. Before, only an empty value was checked, so `prometheus:9090` (parsed as scheme `prometheus`) or `prometheus.monitoring.svc` (no scheme) started the operator and then failed every budget read, so every service failed closed. Valid URLs behave as before.
- The operator stops at startup when `-static-budget` is outside [0,1] and not `-1` (unset). Before, a value such as `1.5` started the operator and then failed every budget read, so every service failed closed; a value such as `-0.5` was read as unset without a message. Valid values behave as before.
- The operator stops at startup when `-argocd-namespace` or an entry of `-allow-ingress-from-namespaces` is not a DNS-1123 label, or an entry of `-allow-ingress-from-cidrs` is not a CIDR (for example `10.0.0.0` without `/32`). Before, it started and the API server refused the NetworkPolicy or the Application on every reconcile, so each service showed a degraded condition. Valid values behave as before.
- New `-kyverno-webhook-config` (default empty, off) and `-kyverno-namespace` (default `kyverno`). With the first set, `AdmissionPolicyReady` reads Kyverno's `ValidatingWebhookConfiguration` and the EndpointSlices of its Service. No ready endpoint, or no such configuration, sets `AdmissionPolicyReady=False/KyvernoWebhookUnavailable` and `Ready=False`; the message says whether `failurePolicy` is `Fail` or `Ignore`. A URL webhook or a failed read is reported as not probed and does not degrade. The probe re-runs every minute. The ClusterRole gains `get` on `validatingwebhookconfigurations` and `list` on `endpointslices`, so apply the new `config/rbac/role.yaml` before setting the flag. The kind e2e now checks the names against Kyverno v1.13.4: it turns the probe on, scales `kyverno-admission-controller` to 0, expects `False/KyvernoWebhookUnavailable`, then scales it back and expects `True`.
- Docs: the README flag table lists `-burn-query-timeout` (default 10s, not documented before), `-allowed-projects`, `-argocd-namespace` and `-namespace-environments`. No code change.
- New `test/e2e/egress.sh`: a kind cluster with Calico instead of kindnet (which does not enforce NetworkPolicy), the operator started with `-enforce-egress`, and real TCP connections. A pod in a service that declared `allowEgressTo: [server]` reaches `server`, cannot reach `other`, and a pod in `default` (no egress policy) does reach `other`, so the block comes from the egress policy. Run it by hand; the CI job is not added yet.
- New field `spec.network.allowEgressToCIDRs`: external destinations by `cidr` and `ports` (1-65535, `protocol` TCP by default, or UDP). The CRD requires at least one port per CIDR and rejects a duplicate CIDR; the operator also rejects a malformed CIDR or one with host bits set. With `-enforce-egress`, each entry becomes one `ipBlock` rule on its ports in `idp-egress`; without the flag it is only reported in `EgressDeclared`, which now also names the CIDR targets. Hostnames are not supported. The Backstage template gains the matching form field. Existing CRs are unaffected, since the field defaults to an empty list. Apply the new CRD before using the field. `EgressDeclared` with nothing declared now says `spec.network` instead of `spec.network.allowEgressTo`.
- New flag `-dns-namespace` (default `kube-system`). With `-enforce-egress`, the `idp-egress` policy admits port 53 to this namespace instead of a fixed `kube-system`, for clusters that run DNS elsewhere (OpenShift: `openshift-dns`). Only that namespace is admitted for DNS, and the `EgressDeclared` message names it. A value that is not a DNS-1123 label stops the operator at startup. Without the flag the policy is unchanged.
- New flag `-enforce-egress` (off by default). When set, each `ServiceDeployment` namespace gets a NetworkPolicy `idp-egress` that selects every pod and allows egress only to pods in the same namespace, port 53 (UDP and TCP) in `kube-system`, and the namespaces listed in `spec.network.allowEgressTo`. All other egress is dropped, so a service that declares nothing reaches only its own namespace and DNS. `EgressDeclared` reads `Enforced` and names the destinations; without the flag its message now says the operator runs without `-enforce-egress` (it used to say no policy is applied yet). Turning the flag off deletes `idp-egress`. Behaviour is unchanged unless the flag is set. Targets are namespaces only, and enforcement needs a CNI that implements NetworkPolicy; the tests cover the policy's contents and its acceptance by a real API server, not dropped traffic.
- New field `spec.network.allowEgressTo`: a list of `namespace` entries naming what the service calls. Slice 1 only declares it. The CRD validates each namespace as a DNS-1123 label and rejects a duplicate; the operator reports the list in a new `EgressDeclared` condition (`Declared` or `NoneDeclared`) whose message says no egress policy is applied. No NetworkPolicy changes, so egress behaviour is the same as before. The Backstage template gains the matching form field. Existing CRs are unaffected, since the field defaults to an empty list. Apply the new CRD before using the field.
- New flag `-namespace-environments=ns-a=prod,ns-b=dev` makes the environment platform-enforced. A `ServiceDeployment` in a listed namespace is gated as the mapped environment (`prod`, `staging` or `dev`), whatever its `spec.environment` says, and `status.budget.environment` records the one used. Namespaces that are not listed keep the `spec.environment` value, so behaviour is unchanged unless the flag is set. A value other than those three, a missing `=`, or one namespace mapped twice stops the operator at startup. The mapping is by the namespace of the `ServiceDeployment` itself, which RBAC controls; a namespace label mapping is not implemented.
- `AdmissionPolicyReady` now reads Kyverno's own status on the `idp-baseline` Policy. A Policy that Kyverno reports not ready (`status.conditions[type=Ready]` false, or the older `status.ready` false) sets `AdmissionPolicyReady=False` with reason `KyvernoPolicyNotReady`, carries Kyverno's reason and message, and makes `Ready` false. Before, the condition read true as soon as the API server stored the Policy. A Policy with no status yet still reads true, with a message saying so. The admission webhook itself is still not probed. The status field shapes are not exercised against a live Kyverno in CI; the kind e2e pins Kyverno v1.13.4 and does not assert them.
- `make release-notes` prints release notes for the commits since the last tag, grouped by conventional-commit type, using git-cliff and the new `cliff.toml`. This file stays hand-written. Commits whose type is not one of feat, fix, docs, perf, refactor, test, chore, ci or build are left out, and git-cliff logs a warning for them. Requires git-cliff on PATH.
- `templates/backstage/catalog-info.yaml` is a Backstage `Location` that registers the software template. The README now shows the `catalog.locations` entry and names the two scaffolder actions the template uses (`fetch:template`, `publish:github:pull-request`) and the GitHub integration the second one needs. A test checks that the file parses and its target is the template.
- The operator now watches Deployments and StatefulSets, so `WorkloadsSelected` updates when a
  workload appears, is deleted or changes its pod-template labels. Before, a label fix in the team's
  repo showed up only at the next requeue (up to 5 minutes). Scaling, image bumps and status writes
  are filtered out. Pods and Argo Rollouts are not watched yet. These two kinds are cached without
  the managed-by label filter, since a team's workloads do not carry it; a transform keeps only the
  metadata and pod-template labels in memory. The ClusterRole gains `watch` on `deployments` and
  `statefulsets` (`config/rbac/role.yaml`); clusters running an older ClusterRole must apply it
  before upgrading, or the cache sync fails.
- `WorkloadsSelected` now also checks the labels of running pods owned by a ReplicaSet or StatefulSet.
  Before, it read only the pod template, so a pod created before the template was fixed kept its old
  labels, stayed outside the PDB, and the condition read `True`. The condition now reads `LabelMissing`
  until that pod is replaced. Pods owned by Jobs or other controllers and pods that finished or are
  terminating are skipped. The message names at most 5 workloads and says "and N more" after that, and
  it now reads "is missing from the pod labels" (was "pod template lacks").
- The operator now has leader election, health probes and a metrics endpoint. New flags:
  `-leader-elect` (default off), `-metrics-bind-address` (default `:8080`) and
  `-health-probe-bind-address` (default `:8081`, serves `/healthz` and `/readyz`).
  `config/manager/manager.yaml` passes `-leader-elect`, exposes both ports and adds liveness and
  readiness probes. New `config/rbac/leader_election_role.yaml` grants the Lease and event
  permissions in `idp-system`; the kustomization includes it. Before this, a second replica would
  have reconciled in parallel, and a hung process was not restarted. `/readyz` is a ping check, so it
  does not yet report whether the cache has synced.

- The controller no longer reconciles on its own status writes. The `ServiceDeployment` watch passes
  spec changes (generation), the start of deletion and creates; the requeue timers still drive the
  budget gate and the Kyverno retry. The standing-verdict message on `BudgetGateReady` no longer
  contains the age of the reading ("5s ago"), which changed on every reconcile and forced a status
  write each time. New `Ready` condition: `False` with reason `Degraded` while a provisioned component
  is not operative (the budget gate holding delivery). `Provisioned` keeps meaning "the objects exist",
  so its reason is no longer `Degraded`; it is `Reconciled` or `ReconciledWithSkips`. Deliberate skips
  do not turn `Ready` false.

- Deleting a ServiceDeployment no longer deletes the team's namespace by default. New
  `spec.deletionPolicy` (`Retain` or `Delete`, default `Retain`): `Retain` leaves the namespace, its
  workloads and PersistentVolumeClaims in place and still deletes the ArgoCD Application; `Delete`
  keeps the old behaviour. Existing objects get `Retain` from the CRD default, so the cascade is now
  opt-in. The Backstage template has a matching field.

- `spec.gitops.project` is checked against a new `-allowed-projects` flag. The operator writes
  ArgoCD Applications with its own privileges, so a team that could name any AppProject could deploy
  with the permissions of the most privileged one. A ServiceDeployment whose project is not listed
  (an omitted project counts as `default`) gets phase `Invalid`, condition `Provisioned=False` with
  reason `ProjectNotAllowed`, and no Application is written. The flag has no default: with it unset
  every ServiceDeployment is rejected, and the operator logs that at startup. `config/manager/manager.yaml`
  passes `-allowed-projects=default` for the quickstart. New `-argocd-namespace` flag (default
  `argocd`) sets where Applications are written and deleted.

- The operator no longer adopts, overwrites or deletes an object it did not create. An existing
  ConfigMap, PodDisruptionBudget, NetworkPolicy, Kyverno Policy or ArgoCD Application whose labels
  lack `managed-by=idp-operator` (or whose owner-namespace is another namespace) is left untouched and
  the component's condition becomes `False` with reason `NotOwned`. This also covers cleanup deletes
  (stale PDB, stale platform NetworkPolicy) and teardown of the Application. Previously a same-named
  object was taken over. See "Ownership rule" in the README
- `WorkloadsSelected` condition: lists Deployments and StatefulSets in the service namespace and
  reports any whose pod template lacks `app.kubernetes.io/name: <service>`, the label the PDB
  selects on (`LabelMissing`, degraded). `NoWorkloads` until something is delivered. Omitted when
  the service has no PDB. Adds a `get;list` RBAC rule on `apps` Deployments and StatefulSets
- `WorkloadsSelected` also checks bare Pods (no controller owner) on their own labels. Pods owned by a
  controller are still judged through the owner's template. Adds a `get;list` RBAC rule on `pods`
- `WorkloadsSelected` also reads Argo Rollouts (`spec.template.metadata.labels`) when the Rollout CRD is installed.
  A cluster without it behaves as before: a NotFound or no-match answer means no Rollouts. Any other list error
  (for example Forbidden) fails the reconcile instead of hiding Rollouts. Adds a `get;list` RBAC rule on `rollouts`
- Backstage software template (`templates/backstage/service-deployment/`): a form that opens a PR adding a
  `ServiceDeployment`. `test/scaffolder` fails if the form drifts from the CRD or the skeleton stops rendering a
  valid manifest
- e2e: on failure, dump pod descriptions, events, operator logs and the
  ServiceDeployment status before the cluster is deleted, so a CI timeout
  explains itself
- e2e: the probe pods run `registry.k8s.io/pause:3.10`, which kind nodes already
  carry, instead of pulling busybox from a public registry (`ErrImagePull`,
  429 on shared runners). `PROBE_IMAGE` overrides it; the script checks the
  image is on the node first

## v0.5.0 — M4, ship

- Dockerfile (distroless, non-root, static binary)
- kind-based end-to-end test: the README quickstart executed, plus the two
  things envtest cannot prove — that the Kyverno baseline actually rejects a
  privileged pod, and that the PDB really selects a correctly labelled workload
- CI: build, vet, gofmt, generated-output-in-sync check, unit + envtest; e2e on
  demand (PR label `e2e`, or manual dispatch)
- OSS hygiene workflow and spec, so the repo is deployable by anyone with
  config-only changes
- Example gallery: `minimal.yaml`, `orders-api.yaml` (full spec),
  `budget-gated.yaml`

The e2e's first real run found two things, both in the test rather than the
operator, and both confirmed against a live cluster rather than assumed:
Kyverno cannot be installed with a client-side apply (its CRDs exceed the
262144-byte `last-applied-configuration` annotation cap), and the label-contract
assertion read `expectedPods` — which is 0 for a bare pod because it derives
from the scale subresource of a controller that isn't there — instead of
`currentHealthy`, which was 1 throughout.

Still open, and not a code gap: "CI green on the first public commit" cannot be
satisfied by any local action. It waits on the repo going public.

## v0.4.0 — M3, budget-aware delivery

- A service's remaining error budget decides whether ArgoCD may sync it
  unattended: `allow` keeps automated sync, `require-human` and `block` take it
  away
- `internal/budget` shares [error-budget-gate](https://github.com/JIUNG9/error-budget-gate)'s
  verdict vocabulary and thresholds, and diverges on one rule deliberately —
  production alone does not require a human here, because the gated action is a
  reviewed commit rather than a remediation invented by automation. The
  comparison is in the README.
- `BurnSource`: a Prometheus implementation over a configurable query template,
  and a static one for demos. No data, `NaN`, or an error is treated as no
  evidence — never as a healthy budget
- The verdict is persisted in `status.budget` and survives operator restarts.
  Tightening is immediate; relaxing waits for three agreeing readings, paced by
  elapsed time rather than reconcile count
- An unreadable burn source holds the last measured verdict for a bounded grace
  period, then tightens. It never loosens
- `spec.tier` and `spec.environment` added; `spec.replicas` and `spec.tier` are
  pointers so an explicit `0` is not silently replaced by the default

## v0.3.0 — M2, policy baseline

- NetworkPolicies: default-deny ingress, re-admitting the namespace itself and
  the platform's declared ingress sources. Egress is deliberately untouched
- Kyverno baseline as unstructured objects, so Kyverno stays optional: without
  its CRDs the golden path still provisions and the status says the guardrail is
  missing
- Cosign image verification when a signing identity is configured.
  `mutateDigest` is explicitly `false` — Kyverno's default rewrites the image tag
  to a digest at admission, which fights the `selfHeal` ArgoCD Application this
  operator provisions for the same service
- Per-component status conditions with an aggregate that distinguishes a
  deliberate skip from a failure

## v0.2.0 — M1, correctness hardening

- Finalizer-based garbage collection of everything provisioned
- PodDisruptionBudget derived from declared replicas: `maxUnavailable: 1` at two
  or more, none below that plus a condition explaining why
- Defaults and validation moved into the CRD schema; generated deepcopy and CRD
  via `controller-gen`
- Drift detection through label-mapped watches; namespace ownership guards
- RBAC markers and installable manifests; envtest suite

## v0.1.0 — the golden path

One `ServiceDeployment` provisions a namespace, an SLO baseline, a
PodDisruptionBudget, and an ArgoCD Application.
