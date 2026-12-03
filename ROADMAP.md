# Roadmap — idp-operator

Four milestones, each sized to roughly one weekend. A milestone is done when its exit
criteria pass, not when the code exists. Status today: the golden-path reconciler
(namespace → SLO baseline → PodDisruptionBudget → ArgoCD Application), spec validation
with status reporting, and fake-client tests at 90% controller coverage.

## M1 — correctness hardening ✅ (v0.2.0)

The reconciler creates objects; it doesn't yet own their whole lifecycle.

- [x] Finalizer (`idp.jiung9.github.io/cleanup`) + garbage collection of everything
      provisioned. Deletion order: ArgoCD Application first, then the namespace (which
      cascades to the ConfigMap/PDB inside it). Every delete is idempotent — partial
      provisioning is safe to unwind because object names are derived, never stored.
      Why a finalizer and not ownerReferences: the namespace is cluster-scoped and the
      Application lives in `argocd` — both outside the CR's namespace, where ownerRefs
      are illegal.
- [x] PDB derived from `spec.replicas` instead of a hardcoded `minAvailable: 1`:
      replicas ≥ 2 → `maxUnavailable: 1` · replicas ≤ 1 → **no PDB**, plus a status
      condition saying why. A single-replica service can't be disruption-safe;
      `minAvailable: 1` would just block node drains without protecting anything. The
      condition makes "intentionally unprotected" distinguishable from "misconfigured".
- [x] Conditions managed with `meta.SetStatusCondition` (real transition times, per-type
      history) — lands before any later milestone adds more condition types.
- [x] Defaults move into the CRD schema (`+kubebuilder:default`); in-controller
      defaulting stays as idempotent defense-in-depth.
- [x] Drift detection: label-mapped `Watches()` on provisioned objects (ownerRefs can't
      cover cluster-scoped or cross-namespace children, so drift is re-queued by label).
- [x] RBAC markers + generated role; installable `config/` manifests.
- [x] `controller-gen`: generated deepcopy + CRD manifests replace the hand-written ones.
- [x] envtest suite alongside the fake-client tests — reconcile against real API-server
      semantics (conflicts, resourceVersion, deletion timestamps).

**Exit:** create → verify → delete round-trip green in envtest (including deletion
mid-provision); `go vet` clean; generated output committed and in sync. **Met.**

Two guards were added that the original list didn't anticipate, both from reconciling
against a real API server: the namespace-ownership check (refuse to adopt a namespace
this operator didn't create, or one owned by another `ServiceDeployment`) and reading
that check through an uncached reader, because the manager cache is label-filtered and
would otherwise hide a foreign namespace — during teardown that gap would have released
the finalizer without deleting anything.

## M2 — policy baseline ✅ (v0.3.0)

Provisioning should hand out guardrails, not just resources.

- [x] NetworkPolicy default-deny **ingress** per provisioned namespace, re-admitting
      the namespace itself and the platform's declared ingress sources
      (`-allow-ingress-from-namespaces`, `-allow-ingress-from-cidrs`).
      **Egress is deliberately untouched** — see the scope note below.
- [x] Kyverno policy baseline: privileged pods and host namespaces rejected, plus
      Cosign signature verification when a signing identity is configured. Applied as
      unstructured objects, so no Kyverno Go dependency. If Kyverno isn't installed,
      `AdmissionPolicyReady=False/KyvernoNotInstalled` and everything else still
      provisions — degrade, don't crash — and the reconcile requeues, because nothing
      in the watch set fires when a CRD is installed later.
- [x] Status conditions per provisioned component (`NamespaceReady`, `SLOReady`,
      `PDBReady`, `NetworkPolicyReady`, `AdmissionPolicyReady`, `DeliveryReady`).
      Component conditions are independent and all surfaced; the aggregate
      `Provisioned` condition distinguishes a **deliberate skip** from a **failure**.
      A strict AND would have reported single-replica services as unprovisioned,
      contradicting M1: a skip is a documented state, and the aggregate's reason names
      every one of them so "degraded" is never silent.

**Exit:** a fresh `ServiceDeployment` yields a namespace carrying the deny-by-default
ingress policies and a Kyverno baseline whose rules say what they enforce, with
`.status.conditions` explaining anything absent. **Met.**

**What this milestone does NOT prove:** envtest runs an API server with no admission
webhooks, so it verifies the policies are provisioned and correct, not that they
*reject* anything. Actual rejection of a privileged or unsigned pod is proven by the
kind-based e2e in M4. Claiming otherwise on envtest evidence would be a lie.

### Scope note: why ingress only

An egress default-deny is only useful once a service can declare what it talks to.
Without that declaration it is an outage with a policy attached, and it cannot be
demonstrated in envtest either — proving it needs a real workload reaching a real
dependency, which is M4's territory. The declaration (`spec.network.allowEgressTo`,
turning declared dependencies into policy) is the natural follow-up and belongs in
its own milestone, not smuggled into this one untested.

## M3 — budget-aware delivery ✅ (v0.4.0)

The SLO baseline is enforced, not just declared: a service's remaining error budget
decides whether ArgoCD may sync it unattended.

- [x] `spec.tier` (0–3) and `spec.environment` join the API. The gated action is fixed
      by construction: automated sync to a declared Git revision — reversible, because
      revert is a sync to the previous revision.
- [x] `internal/budget`: verdict(tier, environment, remaining) sharing
      [error-budget-gate](https://github.com/JIUNG9/error-budget-gate)'s vocabulary and
      thresholds, with **one deliberate divergence** — production alone does not require
      a human here, because the gated action is a human's own reviewed commit rather
      than a remediation a robot invented. The full comparison is in the README and on
      `Evaluate`.
- [x] `BurnSource` returning normalized remaining budget ∈ [0,1]: a Prometheus
      implementation over a configurable query template, and a static one for demos.
      A source that errors, returns no series, or returns NaN is **no evidence** — never
      a healthy budget.
- [x] The verdict is persisted state in `status.budget` (verdict, reading, streak,
      source, timestamp), so it survives operator restarts. Tightening applies
      immediately; relaxing waits for `LooseningStreak` agreeing readings.
- [x] Tests for all three verdicts, flapping, restart survival, and failing closed.

**Exit:** envtest — an exhausted budget takes automated sync off the real Application
object, `.status` explains it, a restarted operator does not restore it on the first
healthy reading, and it converges back to automated once the budget genuinely recovers.
**Met.**

### The bug envtest found that the unit tests could not

The anti-flapping rule first counted **reconciles**. Writing status triggers a watch
event, which triggers another reconcile, so the streak burned from 0 to 3 in
milliseconds and the gate reopened almost the instant a budget blipped upward — the
exact behaviour the rule exists to prevent. Unit tests could never show it: they call
`Reconcile` by hand, so the loop never runs. Re-evaluation is now paced by elapsed
time, which also stops the operator querying Prometheus once per event.

## M4 — ship ✅ (v0.5.0)

- [x] Dockerfile: distroless, non-root, static binary
- [x] kind-based e2e (`test/e2e/e2e.sh`) — the README quickstart executed, **run green
      2026-09-01**. It is the only place that proves what envtest cannot: the Kyverno
      baseline actually **rejects** a privileged pod, and the PDB really selects a
      correctly labelled workload. It also asserts an ordinary pod is still admitted,
      because a baseline that fails every normal manifest gets switched off.
- [x] CI: build, vet, gofmt, generated-output-in-sync, unit + envtest; the kind e2e runs on
      pushes to main and nightly (on a PR only with the `e2e` label, since it builds an image
      and stands up a cluster)
- [x] OSS hygiene workflow + `docs/OSS_HYGIENE.md`, from the shared template
- [x] Example gallery: minimal, full-spec, budget-gated
- [ ] Demo GIF
- [ ] Final review of history and tree for anything non-public, then flip to public

**Exit:** public repo, CI green on the first public commit. **Half met.** The engineering
gate — the e2e — is green. What remains is a push-time event: no local action can make CI
run on a public commit, so that box stays open until the repo is public.

### What the first e2e run found

Both findings were in the test, not the operator — established by inspecting the live
cluster rather than assuming, which is the only reason that claim is worth anything.

1. **Kyverno cannot be installed with a client-side apply.** Its CRDs carry enormous
   descriptions, and client-side apply stores the entire manifest in the
   `last-applied-configuration` annotation, which the API server caps at 262144 bytes.
   It fails on `clusterpolicies` and `policies`. Server-side apply does not write that
   annotation.
2. **The label-contract assertion read the wrong field.** `expectedPods` was 0, which
   looks exactly like a broken selector. It is not: that field derives from the scale
   subresource of whatever controls the pods, and the probe is a bare Pod with no
   Deployment behind it. `currentHealthy` — the count of healthy pods the selector
   actually matched — was 1 throughout.

## The label contract

The PDB (and everything else the operator provisions for a service) selects workloads
by `app.kubernetes.io/name: <service-name>`. The operator never creates the workload —
your GitOps repo does — so your manifests must carry that label. A mislabeled workload
means a PDB that silently selects nothing. The e2e proves the contract end to end;
the `WorkloadsSelected` condition reports any Deployment, StatefulSet or Argo Rollout whose pod template lacks it.
It checks pod templates, the labels of bare Pods and the labels of running pods owned by a ReplicaSet or
StatefulSet. It reads nothing but Deployments, StatefulSets, Rollouts and Pods.

## Next after M4

- **`spec.network.allowEgressTo`** — declared dependencies become egress policy. Split
  out of M2 on purpose. The field, its validation, the `EgressDeclared` status condition
  and the `-enforce-egress` flag (an `idp-egress` NetworkPolicy built from the list) are
  done. The DNS namespace is configurable (`-dns-namespace`). External targets (CIDR and ports, `allowEgressToCIDRs`) are done. A kind e2e on
  Calico (`test/e2e/egress.sh`) shows a declared namespace reachable and an undeclared one
  blocked. Not done: running it in CI (a workflow change).
- **Namespace-label environment mapping** — `-namespace-environments` maps a namespace
  name to an environment and overrides `spec.environment` (done). Mapping by a namespace
  label is not implemented: a team that can label its own namespace could still pick its
  environment, so it needs a label only the platform can set.
  Design note (no code until a label name is chosen):
  - **Who can write a label.** Kubernetes RBAC grants `update` or `patch` on the whole
    `namespaces` resource. It cannot restrict one label key. The built-in `admin`
    ClusterRole gives `get`, `list` and `watch` on namespaces only, so a team bound to
    `admin` inside its own namespace cannot relabel it. A team that holds cluster-wide
    `patch` on namespaces (for example through a self-service namespace tool) can.
  - **Proposed label.** A key under a prefix the platform team owns, for example
    `idp.jiung9.github.io/environment` with the values `prod`, `staging` and `dev`. The
    name is not chosen yet. The operator does not use it today.
  - **Guard.** Without a guard, any holder of namespace `patch` can set the label. A
    `ValidatingAdmissionPolicy` (or Kyverno policy) on `namespaces` would reject changes to
    that key unless the caller is in a platform group. The operator's own service account
    would be exempt only if it ever needs to write the label. It does not need to.
  - **Operator RBAC.** `config/rbac/role.yaml` already grants `get` and `list` on
    `namespaces`. Reading the label needs no new verb. A watch would be new, and the
    existing 5-minute requeue already picks up a changed label.
  - **Precedence.** `-namespace-environments` wins over the label, and the label wins over
    `spec.environment`. An unmapped namespace keeps the spec value, as it does now.
  - **Open decision for June.** Pick the label key, and decide whether the guard policy
    ships in `config/` or in the docs only. Not verified on a live cluster.
- **Kyverno webhook probe** — the operator reads the Policy's own status back (done), but
  a Kyverno whose admission webhook is down can still report the Policy Ready. Probing the
  webhook is the remaining gap. Plan, in three PRs:
  1. A pure function `webhookReadiness` that takes a `ValidatingWebhookConfiguration` and the
     EndpointSlices of the Service it points at and returns ready, no-endpoints, missing or
     unreadable, with unit tests. Done (`internal/controller/webhook_probe.go`), not wired in.
  2. Wire it into `reconcileAdmissionPolicy`: flags `-kyverno-webhook-config` and
     `-kyverno-namespace`, RBAC, a new reason `KyvernoWebhookUnavailable` on
     `AdmissionPolicyReady`, and a re-check timer because those objects are not watched.
     Done. The probe is opt-in: `-kyverno-webhook-config` defaults to empty, because a wrong
     default name would mark every service degraded. RBAC is `get` on
     `validatingwebhookconfigurations` and `list` on `endpointslices` (cluster-wide, since
     the role is a ClusterRole), read uncached so no informer is started. `failurePolicy:
     Ignore` and `Fail` both degrade; the message tells them apart.
  3. kind e2e: scale the Kyverno admission controller to 0 and expect the condition to flip.
     Done (`test/e2e/e2e.sh`): the condition reads `True`, flips to `False/KyvernoWebhookUnavailable`
     with the controller at 0, and returns to `True` when it is scaled back to 1.
  What was checked in Kyverno v1.13.4 (the version the e2e pins): the install manifest ships
  no webhook configurations, Kyverno creates them at runtime. The names come from
  `pkg/config/config.go`: `kyverno-resource-validating-webhook-cfg` for resource admission.
  The install manifest defines the Service `kyverno-svc` in namespace `kyverno`, port 443.
  Checked on a live kind cluster on 2026-12-02 (PR 3): both names hold on v1.13.4.

## Non-goals (for now)

Multi-cluster placement, a UI, Backstage plugin, template scaffolding of the app repo
itself, and reacting to live workload changes (HPA-driven replica counts — v1 derives
disruption policy from the declared spec only). The scope is the reliability golden
path: provisioning with SLOs, disruption budgets, policy, and budget-gated delivery
as defaults.
