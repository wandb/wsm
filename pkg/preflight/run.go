package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	apiv1 "github.com/wandb/operator/api/v1"
	v2 "github.com/wandb/operator/api/v2"
	preflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/operator/pkg/wandb/manifest"
	"github.com/wandb/wsm/pkg/kubectl"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	"oras.land/oras-go/v2/registry/remote/credentials"
	"sigs.k8s.io/controller-runtime/pkg/client"
	sigsyaml "sigs.k8s.io/yaml"
)

// Available reports whether the operator's preflight checks are compiled in.
const Available = true

// CheckRun is one registered check run against one CR field it matched.
type CheckRun struct {
	FieldPath string
	Result    preflight.Result
	// SkippedByCaller marks a check skipped because the caller asked for it: listed
	// in skipPreflights, a cluster check under Offline, or a declined resourceCreate
	// or readWrite check. Its skip reason tells the user nothing new.
	SkippedByCaller bool
}

// ReadCR parses CR YAML and requires apps.wandb.com/v2 with a spec object.
// Without a spec no check matches, so preflight would pass without checking
// anything. Callers reading from a file add the path to the error.
func ReadCR(data []byte) (*unstructured.Unstructured, error) {
	obj := map[string]any{}
	if err := sigsyaml.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("failed to parse CR YAML: %w", err)
	}
	cr := &unstructured.Unstructured{Object: obj}
	if cr.GetAPIVersion() != "apps.wandb.com/v2" {
		return nil, fmt.Errorf("CR is %q, preflight only supports apps.wandb.com/v2", cr.GetAPIVersion())
	}
	if _, ok := obj["spec"].(map[string]any); !ok {
		return nil, errors.New("CR has no spec; set spec to an object (spec: {} for all defaults)")
	}
	return cr, nil
}

// PlannedRun is a registered check matched to one CR field, before it runs.
type PlannedRun struct {
	Check     preflight.Check
	FieldPath string
	value     any
}

// ExecOptions controls how ExecuteChecks runs a plan.
type ExecOptions struct {
	// Resolve resolves ValueOrSecret fields. Nil reads Secrets from the CR's
	// metadata.namespace via wsm's kubectl client, or rejects Secret references
	// when Offline is set.
	Resolve preflight.ValueResolver
	// Offline skips TypeCluster checks and never reads Secrets, so the cluster is
	// never contacted. Static and connection checks still run from this machine.
	Offline bool
	// Mapper answers TypeCluster checks. Nil uses wsm's kubectl discovery when the
	// plan has a cluster check to run.
	Mapper meta.RESTMapper
	// OperatorVersion is compared against the server manifest's
	// requiredOperatorVersion and against OperatorChartVersion.
	OperatorVersion string
	// OperatorChartVersion is the Helm chart release whose OCI tag is checked.
	OperatorChartVersion string
	// OperatorChartRepository overrides the chart OCI repository. Empty lets the
	// operator check derive a mirror from spec.global.imageRegistry or use public W&B.
	OperatorChartRepository string
	// OperatorChartPlainHTTP uses plain HTTP for the operator-chart lookup only;
	// the server-manifest registry keeps the transport set by RegistryAuth.
	OperatorChartPlainHTTP bool
	// WSMVersion is compared with the selected operator chart. The CLI supplies
	// its build-stamped version automatically.
	WSMVersion string
	// RegistryAuth pulls the server manifest from a private registry; nil pulls
	// anonymously.
	RegistryAuth *manifest.RegistryAuth
	// OptionalComponents contains the effective Helm values for optional bundled
	// operators. Nil makes the operator's consistency check report skipped.
	OptionalComponents *preflight.OptionalComponentConfig
	// IsolationNamespaces is the effective operator --isolation-namespaces
	// setting. Empty means the operator watches every namespace.
	IsolationNamespaces []string
	// ObjectStoreWriteProbe records confirmation for external object-store checks
	// to run a temporary write/read/delete cycle. False keeps them read-only.
	ObjectStoreWriteProbe bool
	// Client reads cluster objects for TypeCluster checks and creates probe pods.
	// Set it to pin the run to one cluster; nil builds one from wsm's kubectl
	// config, i.e. whatever context wsm currently targets.
	Client client.Client
	// Discovery answers server-version and served-API checks. Nil builds one from
	// wsm's kubectl config when the plan has a cluster check to run.
	Discovery preflight.KubernetesDiscovery
	// LegacyCRTakeoverAcknowledged records that the user accepted immediate
	// conversion and takeover of an existing v1 CR.
	LegacyCRTakeoverAcknowledged bool
	// HelmApplyMode describes the installed operator Helm release and how wsm
	// will upgrade it. Nil makes helmApplyModeCheck report skipped.
	HelmApplyMode *preflight.HelmApplyModeContext
	// DeclinedResourceCreate records that the user declined the checks that
	// create resources. They are reported skipped instead of run, so the
	// summary still counts them.
	DeclinedResourceCreate bool
	// DeclinedReadWrite records that the user declined checks that write to an
	// external system. They are reported skipped instead of falling back to a
	// read-only form of the same check.
	DeclinedReadWrite bool
}

// PlanChecks lists every registered check whose CRField is present in cr without
// running any, so new upstream checks land on `go get` and callers can show users
// what will run before anything touches the cluster.
func PlanChecks(cr *unstructured.Unstructured) []PlannedRun {
	names := make([]string, 0, len(preflight.Checks))
	for name := range preflight.Checks {
		names = append(names, name)
	}
	sort.Strings(names)

	var plan []PlannedRun
	for _, name := range names {
		check := preflight.Checks[name]
		for _, m := range matchCRField(cr.Object, strings.Split(check.CRField, "."), "") {
			plan = append(plan, PlannedRun{Check: check, FieldPath: m.path, value: m.value})
		}
	}
	return plan
}

// NeedsConfirmation reports whether wsm must ask the user before running a check.
func NeedsConfirmation(c preflight.Check) bool {
	return c.Requires(preflight.ReqResourceCreate)
}

// RequiringConfirmation returns the distinct checks in plan that would run under
// opts and need confirmation, in plan order.
func RequiringConfirmation(cr *unstructured.Unstructured, plan []PlannedRun, opts ExecOptions) []preflight.Check {
	return requiringConfirmation(cr, plan, opts, NeedsConfirmation)
}

// RequiringReadWriteConfirmation returns the distinct checks in plan that
// write to external systems and still need confirmation.
func RequiringReadWriteConfirmation(
	cr *unstructured.Unstructured,
	plan []PlannedRun,
	opts ExecOptions,
) []preflight.Check {
	return requiringConfirmation(cr, plan, opts, func(c preflight.Check) bool {
		return c.Requires(preflight.ReqReadWrite)
	})
}

func requiringConfirmation(
	cr *unstructured.Unstructured,
	plan []PlannedRun,
	opts ExecOptions,
	requiresConfirmation func(preflight.Check) bool,
) []preflight.Check {
	skip := skipList(cr)
	seen := map[string]bool{}
	var out []preflight.Check
	for _, p := range plan {
		if seen[p.Check.Name] || skip[p.Check.Name] || !willRun(p.Check, opts) ||
			!requiresConfirmation(p.Check) {
			continue
		}
		seen[p.Check.Name] = true
		out = append(out, p.Check)
	}
	return out
}

func willRun(c preflight.Check, opts ExecOptions) bool {
	return notRunReason(c, opts) == ""
}

// notRunReason explains why opts keep a check from running, or is empty when it runs.
func notRunReason(c preflight.Check, opts ExecOptions) string {
	switch {
	case opts.Offline && c.Type == preflight.TypeCluster:
		return fmt.Sprintf("%s check not run offline", c.Type)
	case opts.DeclinedResourceCreate && NeedsConfirmation(c):
		return "not run: creating resources in the cluster was declined"
	case opts.DeclinedReadWrite && c.Requires(preflight.ReqReadWrite):
		return "not run: writing temporary data to the configured external system was declined"
	}
	return ""
}

// plansClusterCheck avoids discovery (and a cluster connection) when no cluster
// check will run, including when every cluster check is in skipPreflights.
func plansClusterCheck(plan []PlannedRun, opts ExecOptions, skip map[string]bool) bool {
	for _, p := range plan {
		if p.Check.Type == preflight.TypeCluster && !skip[p.Check.Name] && willRun(p.Check, opts) {
			return true
		}
	}
	return false
}

// plansResourceCreateCheck limits the write client to runs that keep a
// resourceCreate check; read-only runs get only env.Reader.
func plansResourceCreateCheck(plan []PlannedRun, opts ExecOptions, skip map[string]bool) bool {
	for _, p := range plan {
		if !skip[p.Check.Name] && willRun(p.Check, opts) && p.Check.Requires(preflight.ReqResourceCreate) {
			return true
		}
	}
	return false
}

// setCRIdentity fills the CR metadata fields the operator's reconciler passes to
// every check, so metadata and migration checks see the CR being validated.
func setCRIdentity(env *preflight.Env, cr *unstructured.Unstructured) {
	annotations := cr.GetAnnotations()
	env.CRName = cr.GetName()
	env.CRUID = cr.GetUID()
	env.Namespace = cr.GetNamespace()
	env.ConvertedFromV1 = annotations[apiv1.V1ChartAnnotation] != "" && annotations[apiv1.V1ValuesAnnotation] != ""
	env.LegacyV1ValuesJSON = annotations[apiv1.V1ValuesAnnotation]
}

// ExecuteChecks runs a plan from PlanChecks. Confirmation is the caller's job:
// ExecuteChecks runs every check opts allows.
func ExecuteChecks(ctx context.Context, cr *unstructured.Unstructured, plan []PlannedRun, opts ExecOptions) []CheckRun {
	plan = orderByDependsOn(plan)
	passed := map[string]bool{}
	resolve := opts.Resolve
	switch {
	case resolve != nil:
	case opts.Offline:
		resolve = offlineResolver
	default:
		resolve = SecretResolver(cr.GetNamespace())
	}
	env := preflight.Env{
		Resolve:                 resolve,
		Mapper:                  opts.Mapper,
		OperatorVersion:         opts.OperatorVersion,
		OperatorChartVersion:    opts.OperatorChartVersion,
		OperatorChartRepository: opts.OperatorChartRepository,
		OperatorChartPlainHTTP:  opts.OperatorChartPlainHTTP,
		WSMVersion:              opts.WSMVersion,
		RegistryAuth:            opts.RegistryAuth,
		OptionalComponents:      opts.OptionalComponents,
		IsolationNamespaces:     slices.Clone(opts.IsolationNamespaces),
		ObjectStoreWriteProbe:   opts.ObjectStoreWriteProbe,
	}
	var crSpec v2.WeightsAndBiasesSpec
	if rawSpec, ok := cr.Object["spec"]; ok && decodeInto(rawSpec, &crSpec) == nil {
		env.Wandb = &crSpec.Wandb
	}
	skip := skipList(cr)
	env.Discovery = opts.Discovery
	env.LegacyCRTakeoverAcknowledged = opts.LegacyCRTakeoverAcknowledged
	env.HelmApplyMode = opts.HelmApplyMode
	switch {
	case opts.Client != nil:
		env.Reader = opts.Client
		if plansResourceCreateCheck(plan, opts, skip) {
			// ExecuteChecks assumes the caller confirmed every resourceCreate check left in the plan.
			env.Client = opts.Client
		}
		if env.Mapper == nil {
			env.Mapper = opts.Client.RESTMapper()
		}
	case plansClusterCheck(plan, opts, skip):
		// Left nil on error: cluster checks then report unknown instead of aborting the run.
		if env.Mapper == nil {
			if m, err := kubectl.RefreshRESTMapper(); err == nil {
				env.Mapper = m
			}
		}
		// Left nil on error: checks that read objects then report skipped instead of aborting the run.
		if cfg, err := kubectl.GetConfig(); err == nil {
			// Left nil on error: discovery checks then report unknown.
			if env.Discovery == nil {
				if dc, err := discovery.NewDiscoveryClientForConfig(cfg); err == nil {
					env.Discovery = dc
				}
			}
			if c, err := client.New(cfg, client.Options{}); err == nil {
				env.Reader = c
				if plansResourceCreateCheck(plan, opts, skip) {
					// Safe to hand out: runPreflight already got confirmation for resourceCreate checks.
					env.Client = c
				}
			}
		}
	}
	setCRIdentity(&env, cr)

	runs := make([]CheckRun, 0, len(plan))
	for _, p := range plan {
		// Cancelled (e.g. Ctrl+C): don't start another check, possibly another probe pod.
		if ctx.Err() != nil {
			break
		}
		name := p.Check.Name
		run := CheckRun{FieldPath: p.FieldPath}
		spec := p.Check.NewSpec()
		dependency := unmetDependency(p.Check, passed)
		notRun := notRunReason(p.Check, opts)
		switch {
		case skip[name]:
			run.Result = preflight.Result{Check: name, Outcome: preflight.OutcomeSkipped}
			run.SkippedByCaller = true
		case dependency != "":
			run.Result = preflight.Result{Check: name, Outcome: preflight.OutcomeSkipped, Message: "requires " + dependency + " to pass"}
		case notRun != "":
			run.Result = preflight.Result{Check: name, Outcome: preflight.OutcomeSkipped, Message: notRun}
			run.SkippedByCaller = true
		case decodeInto(p.value, spec) != nil:
			run.Result = preflight.Result{Check: name, Outcome: preflight.OutcomeUnknown, Message: fmt.Sprintf("cannot decode %s", p.FieldPath)}
		default:
			if result, invalid := missingDefaultBackendResult(name, spec); invalid {
				run.Result = result
			} else if result, podLocal := podLocalManifestResult(name, spec); podLocal {
				run.Result = result
			} else {
				env.FieldPath = p.FieldPath
				run.Result = p.Check.Run(ctx, spec, env)
			}
		}
		runs = append(runs, run)
		prev, seen := passed[name]
		passed[name] = (!seen || prev) && run.Result.Outcome == preflight.OutcomePass
	}
	collapse(runs)
	return runs
}

// missingDefaultBackendResult mirrors the v2 admission invariant for named
// infrastructure maps. The operator selection checks classify each configured
// instance, but older operator revisions do not reject a populated map that
// lacks the reserved default instance. Keeping the guard on those same checks
// makes client-side preflight agree with admission.
func missingDefaultBackendResult(checkName string, spec any) (preflight.Result, bool) {
	wandbSpec, ok := spec.(*v2.WeightsAndBiasesSpec)
	if !ok || wandbSpec == nil {
		return preflight.Result{}, false
	}

	var service string
	var populated, hasDefault bool
	switch checkName {
	case preflight.MysqlBackendSelectionCheck:
		service = "mysql"
		populated = len(wandbSpec.MySQL) > 0
		_, hasDefault = wandbSpec.MySQL[v2.DefaultInstanceName]
	case preflight.RedisBackendSelectionCheck:
		service = "redis"
		populated = len(wandbSpec.Redis) > 0
		_, hasDefault = wandbSpec.Redis[v2.DefaultInstanceName]
	case preflight.ObjectStoreBackendSelectionCheck:
		service = "objectStore"
		populated = len(wandbSpec.ObjectStore) > 0
		_, hasDefault = wandbSpec.ObjectStore[v2.DefaultInstanceName]
	case preflight.ClickHouseBackendSelectionCheck:
		service = "clickhouse"
		populated = len(wandbSpec.ClickHouse) > 0
		_, hasDefault = wandbSpec.ClickHouse[v2.DefaultInstanceName]
	default:
		return preflight.Result{}, false
	}

	if !populated || hasDefault {
		return preflight.Result{}, false
	}
	return preflight.NewResult(checkName, preflight.OutcomeFail,
		fmt.Sprintf("spec.%s must contain a %q instance when the map is non-empty", service, v2.DefaultInstanceName)), true
}

// podLocalManifestResult skips the server manifest check for a file:// repository.
// That path is resolved inside the operator pod (the air-gapped setup mounts the
// manifest there), so a lookup on this machine can't show the version is unpublished.
func podLocalManifestResult(checkName string, spec any) (preflight.Result, bool) {
	wandbSpec, ok := spec.(*v2.WeightsAndBiasesSpec)
	if !ok || wandbSpec == nil || checkName != preflight.ServerManifestCheck ||
		!strings.HasPrefix(wandbSpec.Wandb.ManifestRepository, "file:") {
		return preflight.Result{}, false
	}
	return preflight.NewResult(checkName, preflight.OutcomeSkipped,
		"notice: file:// manifest repositories are read inside the operator pod and can't be verified from this machine"), true
}

// RunChecks plans and runs every matching check that doesn't create resources. It never asks for confirmation, so
// checks that would (e.g. a probe pod) are left out of the plan: an unprompted run, including `go test` against
// whatever kubeconfig is current, must never create anything in a cluster. To run them, confirm with the user,
// then call ExecuteChecks.
func RunChecks(ctx context.Context, cr *unstructured.Unstructured, resolve preflight.ValueResolver) []CheckRun {
	plan := slices.DeleteFunc(PlanChecks(cr), func(p PlannedRun) bool { return NeedsConfirmation(p.Check) })
	return ExecuteChecks(ctx, cr, plan, ExecOptions{Resolve: resolve})
}

// offlineResolver keeps checks off the cluster: literals resolve, and a Secret
// reference returns ErrSecretUnavailable, which checks report as skipped.
func offlineResolver(_ context.Context, v v2.ValueOrSecret) (string, error) {
	if v.Value != "" {
		return v.Value, nil
	}
	if ref := v.SecretKeyRef(); ref != nil {
		return "", fmt.Errorf("secret %s is not read offline: %w", ref.Name, preflight.ErrSecretUnavailable)
	}
	return "", nil
}

// DockerRegistryAuth uses the credentials from `docker login`, so a manifest in
// a private registry resolves the same way image pulls do on this machine. Nil
// (anonymous) when no Docker config is readable.
func DockerRegistryAuth() *manifest.RegistryAuth {
	store, err := credentials.NewStoreFromDocker(credentials.StoreOptions{})
	if err != nil {
		return nil
	}
	return &manifest.RegistryAuth{Credential: credentials.Credential(store)}
}

// SecretResolver mirrors the operator's external.ResolveValue (internal, not
// importable): a literal wins, otherwise the Secret key is read from namespace,
// and an unset field resolves to "" so the check decides whether it's required.
// Checks never read Secrets themselves; they only call the resolver they're
// handed, so new checks reuse this unchanged.
func SecretResolver(namespace string) preflight.ValueResolver {
	return resolverFor(namespace, kubectl.NewSecretReader(namespace))
}

func SecretResolverWithClient(namespace string, cs kubernetes.Interface) preflight.ValueResolver {
	return resolverFor(namespace, kubectl.NewSecretReaderWithClient(namespace, cs))
}

func resolverFor(namespace string, secrets *kubectl.SecretReader) preflight.ValueResolver {
	return func(ctx context.Context, v v2.ValueOrSecret) (string, error) {
		if v.Value != "" {
			return v.Value, nil
		}
		ref := v.SecretKeyRef()
		if ref == nil {
			return "", nil
		}
		if namespace == "" {
			return "", fmt.Errorf("secret %s is referenced but the CR has no metadata.namespace", ref.Name)
		}
		return secrets.Get(ctx, *ref)
	}
}

// Err reports failed and inconclusive (unknown) runs; nil means the CR passed.
func Err(runs []CheckRun) error {
	var failed, inconclusive []string
	for _, r := range runs {
		label := r.Result.Check + " (" + r.FieldPath + ")"
		switch r.Result.Outcome {
		case preflight.OutcomeFail:
			failed = append(failed, label)
		case preflight.OutcomeUnknown:
			inconclusive = append(inconclusive, label)
		}
	}
	var msgs []string
	if len(failed) > 0 {
		msgs = append(msgs, fmt.Sprintf("%d failed: %s", len(failed), strings.Join(failed, ", ")))
	}
	if len(inconclusive) > 0 {
		msgs = append(msgs, fmt.Sprintf("%d inconclusive: %s", len(inconclusive), strings.Join(inconclusive, ", ")))
	}
	if len(msgs) > 0 {
		return errors.New("preflight checks did not pass: " + strings.Join(msgs, "; "))
	}
	return nil
}

type crFieldMatch struct {
	path  string
	value any
}

// matchCRField walks a registry CRField path; "*" fans out over every instance
// key, so spec.mysql.*.externalMysql matches each instance that sets externalMysql.
func matchCRField(node any, segments []string, path string) []crFieldMatch {
	if len(segments) == 0 {
		if node == nil {
			return nil
		}
		return []crFieldMatch{{path: path, value: node}}
	}
	m, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	if segments[0] != "*" {
		return matchCRField(m[segments[0]], segments[1:], joinFieldPath(path, segments[0]))
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []crFieldMatch
	for _, k := range keys {
		out = append(out, matchCRField(m[k], segments[1:], joinFieldPath(path, k))...)
	}
	return out
}

func joinFieldPath(path, segment string) string {
	if path == "" {
		return segment
	}
	return path + "." + segment
}

func decodeInto(value, spec any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, spec)
}

// skipList is the CR's skipPreflights annotation parsed into check names; both
// RequiringConfirmation and ExecuteChecks use it so a skipped check is never
// confirmed nor run.
func skipList(cr *unstructured.Unstructured) map[string]bool {
	skip := preflight.ParseSkipList(cr.GetAnnotations()[preflight.SkipPreflightsAnnotation])
	// The operator replaced the original combined ClickHouse and object-store
	// checks with explicit variants. Preserve the retired names as aliases so an
	// existing skipPreflights annotation behaves the same in WSM and reconcile.
	if skip[preflight.ExternalClickHouseCheck] {
		skip[preflight.ExternalClickHouseNonReplicatedCheck] = true
		skip[preflight.ExternalClickHouseReplicatedCheck] = true
	}
	if skip[preflight.ExternalObjectStoreCheck] {
		skip[preflight.ExternalObjectStoreS3Check] = true
		skip[preflight.ExternalObjectStoreGCSCheck] = true
		skip[preflight.ExternalObjectStoreAzureCheck] = true
	}
	return skip
}

// collapse lets a passing check stand in for an unreachable failure of a check it covers on the same FieldPath.
// A rejected failure (wrong password, missing database) stays a failure: the covering check can't vouch for it.
func collapse(runs []CheckRun) {
	idx := make(map[string]int, len(runs))
	for i, r := range runs {
		idx[r.Result.Check+"\x00"+r.FieldPath] = i
	}
	for _, r := range runs {
		if r.Result.Outcome != preflight.OutcomePass {
			continue
		}
		for _, name := range preflight.Checks[r.Result.Check].Covers {
			i, ok := idx[name+"\x00"+r.FieldPath]
			if !ok {
				continue
			}
			c := &runs[i].Result
			if c.Outcome != preflight.OutcomeFail || c.Failure != preflight.FailureUnreachable {
				continue
			}
			c.Outcome = preflight.OutcomeSkipped
			c.CoveredBy = r.Result.Check
			c.Message = "not reachable from this machine: " + c.Message
		}
	}
}

// unmetDependency names the first prerequisite that ran and didn't pass. A prerequisite that never matched the CR
// doesn't block: there's nothing it could have reported.
func unmetDependency(c preflight.Check, passed map[string]bool) string {
	for _, d := range c.DependsOn {
		if ok, ran := passed[d]; ran && !ok {
			return d
		}
	}
	return ""
}

// orderByDependsOn stably moves each check after its prerequisites. Dependencies come from the planned checks
// themselves, falling back to the registry for a prerequisite that isn't in the plan. TestRegistryRelations rules
// out cycles in the registry.
func orderByDependsOn(plan []PlannedRun) []PlannedRun {
	deps := make(map[string][]string, len(plan))
	for _, p := range plan {
		deps[p.Check.Name] = p.Check.DependsOn
	}
	depth := map[string]int{}
	var depthOf func(string) int
	depthOf = func(name string) int {
		if d, ok := depth[name]; ok {
			return d
		}
		names, ok := deps[name]
		if !ok {
			names = preflight.Checks[name].DependsOn
		}
		d := 0
		for _, dep := range names {
			d = max(d, depthOf(dep)+1)
		}
		depth[name] = d
		return d
	}
	out := slices.Clone(plan)
	slices.SortStableFunc(out, func(a, b PlannedRun) int { return depthOf(a.Check.Name) - depthOf(b.Check.Name) })
	return out
}
