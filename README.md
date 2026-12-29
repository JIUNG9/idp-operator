# idp-operator

[![ci](https://github.com/JIUNG9/idp-operator/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/JIUNG9/idp-operator/actions/workflows/ci.yml)

A Kubernetes operator that decides, per service, whether ArgoCD may sync automatically,
based on the service's remaining error budget. It reads the budget from Prometheus and
turns automated sync off when the budget is low. Sync stays on while the budget is
healthy, so delivery from Git is not slowed down. See [Budget-aware delivery](#budget-aware-delivery).

The gate sits on top of a golden-path provisioner. One `ServiceDeployment` manifest
creates what a production service needs on day one:

- a **namespace**, labeled with ownership
- an **SLO baseline**, a machine-readable reliability contract (`99.9%` availability,
  `300ms` p99 by default; the SLO cannot be left out)
- a **PodDisruptionBudget** derived from the declared replicas (single-replica services
  get a status condition instead of a PDB that would block node drains)
- **NetworkPolicies** that deny ingress by default and allow only the namespace
  itself and the platform's declared ingress path
- a **Kyverno baseline** rejecting privileged pods and host namespaces, and verifying
  image signatures when the platform has a signing identity configured
- an **ArgoCD Application** whose automated sync is controlled by the budget gate

```yaml
apiVersion: idp.jiung9.github.io/v1alpha1
kind: ServiceDeployment
metadata:
  name: orders-api
  namespace: idp-system
spec:
  team: checkout
  gitops:
    repoURL: https://github.com/acme-corp/orders-api-deploy
    path: overlays/prod
```

That's the whole onboarding. See `examples/orders-api.yaml` for the full shape.

Teams that use Backstage can fill in a form instead: see [Backstage template](#backstage-template).

Every component reports its own status condition: `NamespaceReady`, `SLOReady`,
`PDBReady`, `NetworkPolicyReady`, `EgressDeclared`, `AdmissionPolicyReady`, `BudgetGateReady`,
`DeliveryReady`, `WorkloadsSelected`, plus two aggregates. `Provisioned` is `True` when the objects exist and
names anything that was skipped. `Ready` is `False` with reason `Degraded` while a provisioned component is not
operative, for example when the budget gate has stopped automated sync. A missing guardrail is reported in the status and never reads as healthy.

`WorkloadsSelected` reads the Deployments, StatefulSets, Argo Rollouts and bare Pods in the service namespace and
reports any whose pod template (or, for a Pod, labels) lacks `app.kubernetes.io/name: <service>`, the label the PDB
selects on. It also checks the labels of the running pods that ReplicaSets and StatefulSets created, so a pod made before the template was fixed is reported until it is replaced. It is absent for services without a PDB, and reads `NoWorkloads` until the first
workload is delivered. Argo Rollouts are read only when their CRD is installed. Pods owned by Jobs, DaemonSets or other controllers, and pods that finished or are terminating, are not checked. A message names at most 5 workloads. It never
edits a workload. A change to a Deployment's or StatefulSet's pod-template labels, or one appearing or being deleted, triggers a reconcile; a pod or Rollout change is picked up at the next requeue.

## Allowed ArgoCD projects

The operator creates each ArgoCD Application with its own credentials, and the Application's
`spec.gitops.project` decides which repositories, clusters and namespaces that Application may use.
If a team could name any project, it could deploy with the permissions of the most privileged one.
Start the operator with `-allowed-projects=team-apps,sandbox` (comma-separated) and only those
values are accepted. Matching is exact, an omitted project counts as `default`, and `default` is
rejected unless you list it. With the flag unset every ServiceDeployment is rejected.

A rejected ServiceDeployment has phase `Invalid` and `Provisioned=False` and `Ready=False` with reason
`ProjectNotAllowed`; nothing is created. `-argocd-namespace` (default `argocd`) sets the namespace
the Applications are written to.

## Status: early development

This is a young project and says so. What works today:

- `ServiceDeployment` API types + CRD, with schema defaulting and validation
- Reconciler provisioning namespace → SLO baseline → PDB → NetworkPolicies →
  Kyverno baseline → budget-gated ArgoCD Application, with finalizer-based cleanup
- Error-budget gating of automated delivery, with the verdict persisted so it
  survives restarts
- Spec validation with clear rejection reasons (surfaced in `.status`)
- Unit, fake-client, and envtest suites (`make test`)
- A kind-based end-to-end test (`./test/e2e/e2e.sh`) that runs the quickstart on a real
  cluster and checks three things envtest structurally cannot: that the Kyverno
  baseline **rejects** a privileged pod rather than merely existing, that the
  PodDisruptionBudget really selects a correctly labelled workload, and that the
  Kyverno webhook probe notices an admission controller with no pod
- A second kind test (`./test/e2e/egress.sh`) on a Calico cluster that shows `-enforce-egress`
  dropping a connection: a service reaches the namespace it declared and not one it did not

## Why SLO-first

Most IDPs treat reliability as something teams add later. This one bakes the SLO
into provisioning: every service gets a target the moment it exists, and that
target is not decoration — it decides whether the service is still allowed to
deploy itself. The golden path is a reliability path.

## Budget-aware delivery

Point the operator at Prometheus and every service's ArgoCD sync policy becomes a
function of its remaining error budget:

| Verdict | What happens |
| --- | --- |
| `allow` | Automated sync stays on. Push to Git, it ships. |
| `require-human` | Automated sync is removed; someone syncs deliberately. |
| `block` | Same mechanism — ArgoCD has no stronger stop — but the status says this is an emergency, not a speed bump. |

The verdict lives in `status.budget` alongside the reading it came from, so
`kubectl get servicedeployment` shows you which services have deployed themselves
into a corner.

**Tightening is immediate. Relaxing waits for three agreeing readings**, paced by
`-budget-reevaluation-interval` rather than by reconcile count — the operator's own
status writes trigger reconciles, so a reconcile-counted streak would burn through
in milliseconds and reopen the gate the instant a budget blipped upward.

**A burn source that cannot be read is not a healthy budget.** If Prometheus is
down or the query returns nothing, the operator holds the last verdict it actually
measured — for a while. A Prometheus restart is not a reliability event, and turning
every scrape blip into a delivery freeze teaches people to rip the gate out. But the
hold is bounded at three re-evaluation intervals, because monitoring tends to fail
alongside the things it monitors: an unbounded hold would keep delivery unattended
through exactly the incident nobody can see. Past that, an unreadable budget tightens
the gate to `require-human`. It never loosens one — a `block` that cannot be
re-measured stays a `block`.

### How this relates to error-budget-gate

This shares [error-budget-gate](https://github.com/JIUNG9/error-budget-gate)'s
verdict vocabulary and its budget thresholds. It is a native Go implementation of
the same idea, not a port of the Python — and one rule differs on purpose:

| Situation | error-budget-gate | this operator |
| --- | --- | --- |
| Budget exhausted | block | block |
| Tier-0 in production | block | block once the budget is low |
| Production, healthy budget | require-human | **allow** |
| Production, budget under 25% | require-human | require-human |
| Non-production, budget under 25% | require-human | **allow** |

error-budget-gate asks for a human on any production action because the action it
gates is one an automated remediation system invented by itself. What gets gated
here is delivery of a commit a human already wrote, reviewed and merged. Copying
the rule verbatim would take automated sync away from every production service
forever — not a safety property, just the headline feature switched off in the only
environment anyone cares about. So production alone allows here; a depleted budget
is what stops it. And a dev service with a low budget keeps shipping, because
stopping it is friction with nothing on the other side.

## Platform configuration

Settings that belong to the cluster rather than to any one service are operator flags, not
spec fields:

| Flag | What it does |
| --- | --- |
| `-allow-ingress-from-namespaces` | Namespaces allowed to reach every service — typically your ingress controller's. **Without this, nothing outside a service's own namespace can reach it.** |
| `-enforce-egress` | Turns each service's `spec.network.allowEgressTo` into a NetworkPolicy that drops all other egress. Off by default. Needs a CNI that enforces NetworkPolicy |
| `-dns-namespace` | Namespace where cluster DNS runs, default `kube-system`. Used only with `-enforce-egress`: the egress policy admits port 53 to it. Must be a DNS-1123 label |
| `-allow-ingress-from-cidrs` | Source ranges for load balancers that target pod IPs directly and have no namespace to select (AWS Load Balancer Controller with `target-type=ip`, for one) |
| `-cosign-key-file` | PEM public key, usually a mounted Secret, that images must be signed with. The operator refuses to start if the file is empty or not a PEM `PUBLIC KEY` block |
| `-cosign-issuer` / `-cosign-subject` | Keyless (Fulcio) verification instead of a key. The issuer must be an `https://` URL with a host |
| `-verify-image-references` | Image globs verification applies to (default `*`) |
| `-require-image-digests` | Reject images referenced by tag. Off by default; see below |
| `-allowed-projects` | ArgoCD AppProjects a `ServiceDeployment` may name in `spec.gitops.project`. Unset rejects every `ServiceDeployment`; see [Allowed ArgoCD projects](#allowed-argocd-projects) |
| `-kyverno-webhook-config` | Name of Kyverno's `ValidatingWebhookConfiguration` (`kyverno-resource-validating-webhook-cfg` on Kyverno v1.13). When set, `AdmissionPolicyReady` goes `False/KyvernoWebhookUnavailable` if a webhook's Service has no ready endpoint or the configuration does not exist. A value that is not a DNS-1123 subdomain stops the operator at startup. Off by default; see [What this operator does not check](#what-this-operator-does-not-check) |
| `-kyverno-namespace` | Namespace of Kyverno's admission Service (default `kyverno`), where its EndpointSlices are listed. Used only with `-kyverno-webhook-config`. Must be a DNS-1123 label |
| `-argocd-namespace` | Namespace the ArgoCD Applications are written to (default `argocd`) |
| `-namespace-environments` | `namespace=environment` pairs (`prod`, `staging`, `dev`) that override `spec.environment` for objects in a listed namespace; see the `spec.environment` note below |
| `-prometheus-url` | Where to read error budgets from, as `http://` or `https://` with a host. Any other value stops the operator at startup. **Empty means delivery is not budget-gated at all** |
| `-burn-query` | Go template for the instant query returning a service's error ratio (`{{.Namespace}}`, `{{.Name}}`, `{{.Window}}`, `{{.AvailabilityTarget}}`). An unknown field stops the operator at startup |
| `-burn-query-timeout` | How long one Prometheus query may take before the reading counts as no evidence and the gate fails closed (default 10s) |
| `-budget-reevaluation-interval` | How stale a reading may get, and the pace of the anti-flapping rule (default 5m) |
| `-static-budget` | A fixed budget fraction in [0,1] instead of Prometheus; -1 turns it off. Anything else stops the operator at start. Demos and testing only |

Process flags:

| Flag | What it does |
| --- | --- |
| `-leader-elect` | Elect a leader through a `coordination.k8s.io` Lease in the operator's namespace so one replica reconciles at a time. Default off; `config/manager/manager.yaml` turns it on and ships the Role for the Lease |
| `-metrics-bind-address` | Prometheus metrics endpoint (default `:8080`, plain HTTP, `0` disables). Restrict it with a NetworkPolicy |
| `-health-probe-bind-address` | `/healthz` and `/readyz` (default `:8081`, `0` disables). Both report that the process is up; a standby replica is ready |

Without a signing identity the workload rules still ship and the status condition
says plainly that signatures are **not** verified.

### Two decisions worth knowing about

**Image verification never rewrites the image.** Kyverno's `verifyImages` defaults
to `mutateDigest: true`, replacing the tag with the verified digest at admission.
Every service here also gets an ArgoCD Application with `selfHeal` on, so that
rewrite becomes a standing fight: Kyverno mutates, ArgoCD sees drift from Git and
puts the tag back, Kyverno mutates again. This operator verifies the signature and
leaves the reference alone.

That has a cost, and it should be stated plainly: verifying a tag is a check with
a shelf life. The tag can be moved to an unsigned image after admission, or before
the kubelet pulls it, and what runs is not what was verified. Closing that gap
means the workload must name a digest — which is why `-require-image-digests`
exists, and why the digest has to come from the pipeline that builds your
manifests rather than from admission. It is off by default because turning it on
rejects every tag-based manifest in the cluster.

**Ingress is denied by default; egress is not, unless you turn it on.** Without
`-enforce-egress` the baseline limits who can reach a service, not what a
compromised pod inside it can reach. With the flag on, each service's egress is
limited to what it declared in `allowEgressTo` (see "Declaring egress
dependencies"). It stays off by default because a service that has not declared a
dependency loses access to it.

## What this operator does not check

- **Kyverno's admission webhook, unless you set `-kyverno-webhook-config`.** The operator
  writes the Policy and reads Kyverno's own status on it back
  (`status.conditions[type=Ready]`, else `status.ready`). A policy Kyverno reports as not
  ready sets `AdmissionPolicyReady=False/KyvernoPolicyNotReady` and `Ready=False`. A policy
  with no status yet reads true and the message says Kyverno has not reported. By default
  the webhook itself is not probed: a Kyverno whose webhook is down can still admit
  privileged pods while the Policy status reads Ready. With `-kyverno-webhook-config` set,
  each reconcile (and a re-check every minute, because neither object is watched) reads that
  `ValidatingWebhookConfiguration` and the EndpointSlices in `-kyverno-namespace`. A webhook
  whose Service has no ready endpoint, or a configuration that does not exist, sets
  `AdmissionPolicyReady=False/KyvernoWebhookUnavailable` and `Ready=False`. The message says
  whether the webhook's `failurePolicy` is `Fail` (covered pods are rejected) or `Ignore`
  (pods are admitted without the policy). A webhook that uses a URL instead of a Service,
  or an API read that fails (missing RBAC, API error), is not judged: the condition stays
  true and the message says the webhook was not probed. The kind e2e runs the probe
  against Kyverno v1.13.4: the condition reads true, turns `False/KyvernoWebhookUnavailable`
  when the admission controller is scaled to 0, and recovers when it is scaled back to 1.
- **`spec.environment` is a declaration unless you map the namespace.** By default a team
  that can edit its own `ServiceDeployment` can relabel a production service as `dev` and win
  back automated delivery in the 0–25% band. Start the operator with
  `-namespace-environments=payments=prod,sandbox=dev` and a `ServiceDeployment` in a listed
  namespace is gated as the mapped environment whatever its spec says; namespaces that are not
  listed keep the spec value. The mapping uses the namespace the object lives in, so it holds
  as long as cluster RBAC limits who can create objects there. Without the flag, two things
  bound the relabel: an *exhausted* budget blocks in every environment, and the gate records
  the environment and tier it used into `status.budget`.
- **Whether your metrics mean what the burn query assumes.** The default query
  counts `http_requests_total` with a `5..` status. If your services do not emit
  that, replace it with `-burn-query`; a query that matches nothing, returns NaN, or
  returns a negative value is treated as no evidence and fails closed, which is safe but not useful.

## Ownership rule

The operator writes a ConfigMap (`slo-baseline`), PodDisruptionBudget, NetworkPolicies,
Kyverno Policy and ArgoCD Application under names it derives from the `ServiceDeployment`.
It reads the live object, bypassing its label-filtered cache, before every write and every
cleanup delete. It writes to or deletes an existing object only when both hold:

- `app.kubernetes.io/managed-by` is `idp-operator`;
- `idp.jiung9.github.io/owner-namespace` is empty (older objects) or equals the
  `ServiceDeployment`'s namespace.

Otherwise it changes nothing and sets the failing component's condition (and
`Provisioned`) to `False` with reason `NotOwned`. Delete or relabel the object to proceed.
On teardown an Application it does not own is left in place and the finalizer is still
removed. The namespace follows the same rule.

## Deleting a ServiceDeployment

`spec.deletionPolicy` decides what happens to the namespace:

| Value | On delete |
|---|---|
| `Retain` (default) | The namespace, its workloads and its PersistentVolumeClaims stay. The ArgoCD Application is deleted, so ArgoCD stops managing them. |
| `Delete` | The namespace is deleted, and Kubernetes deletes everything inside it, PVCs included. |

Applying a `ServiceDeployment` with the same name again adopts a retained namespace, because its
owner label still matches. To remove a retained namespace, run `kubectl delete namespace <name>`.

## Declaring egress dependencies

`spec.network.allowEgressTo` lists the namespaces a service calls:

```yaml
spec:
  network:
    allowEgressTo:
      - namespace: payments
      - namespace: ledger
```

Each `namespace` must be a DNS-1123 label, and a namespace may appear once. The operator records
the list in the `EgressDeclared` condition.

`spec.network.allowEgressToCIDRs` lists destinations outside the cluster by address range and ports:

```yaml
spec:
  network:
    allowEgressToCIDRs:
      - cidr: 203.0.113.0/24
        ports:
          - port: 443
          - port: 53
            protocol: UDP
```

`cidr` must be in network form (host bits zero, IPv4 or IPv6) and may appear once. `ports` needs at
least one entry, each from 1 to 65535, `protocol` `TCP` (the default) or `UDP`. A CIDR with no ports is
rejected, because it would open every port on the range. `0.0.0.0/0` is accepted, so it is the platform
team's call whether to allow it in review.

**Without `-enforce-egress`, egress stays unrestricted** and the condition message says so.

**With `-enforce-egress`, the operator creates a NetworkPolicy named `idp-egress`** in the service's
namespace. It selects every pod and allows egress only to: pods in the same namespace, port 53 (UDP and
TCP) in the DNS namespace (`kube-system`, or the value of `-dns-namespace`), every pod in each declared namespace, and each declared CIDR on its listed ports (one `ipBlock` rule per CIDR). All other egress is dropped, so
a service that declares nothing can reach only its own namespace and DNS. The condition reason is
`Enforced`. Turning the flag off again deletes `idp-egress`.

Limits:

- The policy is only as strong as the CNI. envtest has no CNI, so `make test` proves only that the API
  server accepts the policy and that its rules list the declared targets. `test/e2e/egress.sh` shows
  traffic between namespaces being allowed and dropped on Calico. It does not test CIDR targets or
  other CNIs, and CI does not run it yet.
- Namespace targets cover every pod and port in the namespace. External targets are address ranges: hostnames (FQDN) are not supported, and `ipBlock` is matched on the destination address the CNI sees, so a range behind a NAT or a service mesh egress gateway may need the gateway's address instead.
- DNS is admitted in one namespace only. Set `-dns-namespace` when it is not `kube-system`.
- Turn the flag on only after teams have declared their dependencies. Calls to the Kubernetes API server
  and to external services are dropped too.

## The label contract

The PDB selects workloads by `app.kubernetes.io/name: <service-name>`. The operator
never creates your workload — your GitOps repo does — so your manifests must carry
that label, or the PDB silently selects nothing.

## Backstage template

`templates/backstage/service-deployment/` is a software template (`scaffolder.backstage.io/v1beta3`).
The form collects the `ServiceDeployment` fields, renders `skeleton/` into `services/<name>.yaml`, and opens a
pull request with `publish:github:pull-request`. The operator picks the manifest up after it merges, so the
form never talks to the cluster.

To use it, register it in your Backstage catalog and change `owner` and `repo` in the
`pull-request` step to the repository your platform manifests are applied from. `templates/backstage/catalog-info.yaml`
is a `Location` that points at the template. Add its URL to `app-config.yaml`:

```yaml
catalog:
  rules:
    - allow: [Template, Location]
  locations:
    - type: url
      target: https://github.com/<your-org>/idp-operator/blob/main/templates/backstage/catalog-info.yaml
```

The template uses two scaffolder actions, `fetch:template` and `publish:github:pull-request`. Both ship with
Backstage's scaffolder backend. `publish:github:pull-request` needs a GitHub integration (`integrations.github`
in `app-config.yaml`) whose token or app can push a branch and open pull requests on the target repository.
The catalog's `rules` must allow the `Template` kind, or the entry registers but never shows in the "Create" page.

 The skeleton writes
`namespace: idp-system`, the namespace used in `examples/`; edit it if the operator watches another one.

The form is a second copy of the CRD schema, so `go test ./test/scaffolder` checks it: every spec field has a form
field with the same type, default, enum, bounds and pattern, the CRD's required fields are required in the form,
and the skeleton renders to a manifest that decodes into the API type. Changing the CRD without the form fails
that test.

## Roadmap

See [ROADMAP.md](ROADMAP.md). Next up: a namespace-label mapping for `spec.environment`.

## Development

```
make tools     # controller-gen + setup-envtest
make test      # vet + unit + envtest
make manifests # regenerate CRD and RBAC from markers
make release-notes # release notes since the last tag (needs git-cliff)
```

The end-to-end test needs Docker and kind. It creates a throwaway cluster and
deletes it on exit:

```
./test/e2e/e2e.sh          # KEEP=1 to leave the cluster up for inspection
./test/e2e/egress.sh       # Calico cluster; egress enforcement, about 4 minutes
```

`egress.sh` needs network access to `raw.githubusercontent.com` (the Calico manifest) and
`registry.k8s.io` (the probe image). It is not part of the CI workflow yet.

## License

MIT
