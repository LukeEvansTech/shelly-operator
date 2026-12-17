# shelly-operator - AI Agent Guide

## Project Structure

Single-group Kubebuilder v4 layout (`PROJECT` has no `multigroup: true`). Example CRs in `config/samples/*` are hand-edited. Converting to multi-group starts with `kubebuilder edit --multigroup=true`; follow the Kubebuilder Book for the file moves.

## Critical Rules

### Never Edit These (Auto-Generated)
- `config/crd/bases/*.yaml` - from `make manifests`
- `config/rbac/role.yaml` - from `make manifests`
- `config/webhook/manifests.yaml` - from `make manifests`
- `**/zz_generated.*.go` - from `make generate`
- `PROJECT` - from `kubebuilder [OPTIONS]`

### Never Remove Scaffold Markers
Do NOT delete `// +kubebuilder:scaffold:*` comments. CLI injects code at these markers.

### Keep Project Structure
Do not move files around. The CLI expects files in specific locations.

### Always Use CLI Commands
Always use `kubebuilder create api` and `kubebuilder create webhook` to scaffold. Do NOT create files manually.

### E2E Tests Require an Isolated Kind Cluster
The e2e tests are designed to validate the solution in an isolated environment (similar to GitHub Actions CI).
Ensure you run them against a dedicated [Kind](https://kind.sigs.k8s.io/) cluster (not your “real” dev/prod cluster).

## After Making Changes

**After editing `*_types.go` or markers:**
```
make manifests  # Regenerate CRDs/RBAC from markers
make generate   # Regenerate DeepCopy methods
```

**After editing `*.go` files:**
```
make lint-fix   # Auto-fix code style
make test       # Run unit tests
```

## CLI Commands Cheat Sheet

- New API: `kubebuilder create api --group <group> --version <version> --kind <Kind>`
- Webhook: `kubebuilder create webhook --group <group> --version <version> --kind <Kind> --defaulting --programmatic-validation`
- Controller for a core or external type: add `--controller=true --resource=false`. An external type (cert-manager, Argo CD) also takes `--external-api-path=<go package> --external-api-domain=<domain> --external-api-module=<module>`; append `@<version>` to the module only when go.mod's version will not do.
- Reference implementation (status conditions, finalizers, owner references, events, idempotent reconciliation): `kubebuilder create api --group example --version v1alpha1 --kind MyApp --image=<your-image> --plugins=deploy-image.go.kubebuilder.io/v1-alpha`

## Testing & Development

Tests use **Ginkgo + Gomega** (BDD style) on envtest. Check `suite_test.go` for setup.

## Deployment Workflow

Build, install and deploy: `README.md` § "To Deploy on the cluster". For a Kind cluster, replace the push with `kind load docker-image $IMG --name <cluster>`.

Debug: `kubectl logs -n <project>-system deployment/<project>-controller-manager -c manager -f`

### API Design

Markers go in `api/<version>/*_types.go`; see the Markers Reference below.

- **Use** `metav1.Condition` for status (not custom string fields)
- **Use predefined types**: `metav1.Time` instead of `string` for dates
- **Follow K8s API conventions**: Standard field names (`spec`, `status`, `metadata`)

### Controller Design

RBAC comes from `// +kubebuilder:rbac:groups=<group>,resources=<plural>[/status|/finalizers],verbs=<verbs>` markers in `internal/controller/*_controller.go`.

**Implementation rules:**
- **Idempotent reconciliation**: Safe to run multiple times
- **Re-fetch before updates**: `r.Get(ctx, req.NamespacedName, obj)` before `r.Update` to avoid conflicts
- **Structured logging**: `log := log.FromContext(ctx); log.Info("msg", "key", val)`
- **Owner references**: Enable automatic garbage collection (`SetControllerReference`)
- **Watch secondary resources**: Use `.Owns()` or `.Watches()`, not just `RequeueAfter`
- **Finalizers**: Clean up external resources (buckets, VMs, DNS entries)

### Logging

**Follow Kubernetes logging message style guidelines:**

- Start from a capital letter
- Do not end the message with a period
- Active voice: subject present (`"Deployment could not create Pod"`) or omitted (`"Could not create Pod"`)
- Past tense: `"Could not delete Pod"` not `"Cannot delete Pod"`
- Specify object type: `"Deleted Pod"` not `"Deleted"`
- Balanced key-value pairs

**Reference:** https://github.com/kubernetes/community/blob/master/contributors/devel/sig-instrumentation/logging.md#message-style-guidelines

### Webhooks
- **Create all types together**: `--defaulting --programmatic-validation --conversion`
- **When`--force`is used**: Backup custom logic first, then restore after scaffolding
- **For multi-version APIs**: Use hub-and-spoke pattern (`--conversion --spoke v2`)
  - Hub version: Usually oldest stable version (v1)
  - Spoke versions: Newer versions that convert to/from hub (v2, v3)
  - Example: `--group crew --version v1 --kind Captain --conversion --spoke v2` (v1 is hub, v2 is spoke)

## Distribution Options

- **YAML bundle**: `make build-installer IMG=<registry>/<project>:tag` writes `dist/install.yaml` (`README.md` § "By providing a bundle with all YAML files"). Commit that file when distributing this way.
- **Helm chart**: `charts/shelly-operator/`. After `make manifests` changes a CRD, run `make chart-crds schemas` and commit the result; CI fails when the chart CRDs or `schemas/` drift.
- Regenerating a chart with `kubebuilder edit --plugins=helm/v2-alpha --force` overwrites it: back up custom `values.yaml` and `manager/manager.yaml` first, then restore them.

## References

### Essential Reading
- **Kubebuilder Book**: https://book.kubebuilder.io (comprehensive guide)
- **controller-runtime FAQ**: https://github.com/kubernetes-sigs/controller-runtime/blob/main/FAQ.md (common patterns and questions)
- **Good Practices**: https://book.kubebuilder.io/reference/good-practices.html (why reconciliation is idempotent, status conditions, etc.)

### API Design & Implementation
- **API Conventions**: https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md
- **Operator Pattern**: https://kubernetes.io/docs/concepts/extend-kubernetes/operator/
- **Markers Reference**: https://book.kubebuilder.io/reference/markers.html

### Tools & Libraries
- **controller-runtime**: https://github.com/kubernetes-sigs/controller-runtime
- **controller-tools**: https://github.com/kubernetes-sigs/controller-tools
- **Kubebuilder Repo**: https://github.com/kubernetes-sigs/kubebuilder
