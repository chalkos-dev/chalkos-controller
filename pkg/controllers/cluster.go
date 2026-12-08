package controllers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/secretsource"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
	"github.com/chalkos-dev/chalkos/pkg/strs"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
	"github.com/chalkos-dev/chalkos-controller/pkg/secretstore"
)

// Reasons of the conditions the Cluster reconciler sets.
const (
	// ReasonBuilt: the namespace's objects build a fleet, and each node of the cluster a config.
	ReasonBuilt = "Built"
	// ReasonBuildFailed: the namespace's objects build no fleet.
	ReasonBuildFailed = "BuildFailed"
	// ReasonNotInCluster: a Machine whose pool names the cluster is no node of it, as when its
	// pool no longer lists it.
	ReasonNotInCluster = "NotInCluster"
	// ReasonNodeConfigFailed: of some nodes of the cluster no config builds.
	ReasonNodeConfigFailed = "NodeConfigFailed"
	// ReasonNotObserved: a Machine's desired config version is known, and the controller has not
	// read the config its node runs.
	ReasonNotObserved = "NotObserved"
	// ReasonSecretSources: a Secret source of a Machine's config does not resolve, so its desired
	// version is unknown: the source names a provider other than kubernetes://, or a Secret or
	// key the namespace lacks.
	ReasonSecretSources = "SecretSources"
	// ReasonLeaseHeld: another executor, such as chalkctl --here, holds the cluster's Lease.
	ReasonLeaseHeld = "LeaseHeld"
	// ReasonDesiredUnknown: the desired image or config of a node is not known, as while its
	// pool's image or a Secret source does not answer, so the controller neither starts nor
	// stops a run.
	ReasonDesiredUnknown = "DesiredUnknown"
)

// startRetry is how soon the Cluster reconciler tries again a start the run manager refused, as
// one before the manager runs.
const startRetry = 10 * time.Second

// AnnotationAbandonRun on a Cluster names the ID of an unfinished run, as one chalkctl left, that
// the operator abandons: the controller treats it as over and starts a new run in its place.
const AnnotationAbandonRun = "fleet.chalkos.dev/abandon-run"

// readRetry is how soon the Cluster reconciler tries again when a Secret source does not
// resolve or a pool's image cannot be read. The controller watches neither Secrets nor
// registries, so a Secret created later reaches the desired version this way, and an image that
// answers later the desired root hash.
const readRetry = time.Minute

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets;clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machineconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get

// ClusterReconciler builds the fleet of a Cluster's namespace and writes what it gives the
// cluster: its members in the Cluster's status and each member's desired config version and the
// root hash of its pool's image in its Machine's status. A fleet that does not build makes the
// Cluster not ready, and the UpToDate condition of its Machines unknown. With Runs, it decides
// the cluster's runs with runs.Decide, starts and stops them, and says why in the Progressing and
// Initialized conditions.
type ClusterReconciler struct {
	Client client.Client
	// SecretReader reads the Secrets that kubernetes://<secret>/<key> sources name, one Get each,
	// the secrets store, and the Cluster's run record: the manager's API reader, past the cache,
	// so the controller neither lists nor watches the namespace's Secrets, and decides from the
	// record a job that just ended saved.
	SecretReader client.Reader
	// Concurrency is how many Clusters it works on at once, so that a registry that does not
	// answer holds up one worker, not every cluster.
	Concurrency int
	// Runs runs the clusters' jobs; nil starts none. Its Ended is JobEnded.
	Runs *runs.Manager
	// Observations are when the Machine reconciler last read each node.
	Observations *Observations
	// RetryAfter is how long a failed run, or one that failed to start, waits before it is tried
	// again; LeaseRetry how soon a cluster whose Lease another executor held is tried again;
	// Resync how often a cluster is looked at again without a change, for a node that changed by
	// itself.
	RetryAfter, LeaseRetry, Resync time.Duration

	ended chan event.GenericEvent
}

// SetupWithManager registers the reconciler. It runs for every Cluster of a namespace when any
// fleet object of the namespace changes, since each can change every cluster's nodes and their
// documents, and whether the namespace builds at all; for a Machine whose node the controller
// read anew; and for a cluster whose job ended.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.ended = make(chan event.GenericEvent, 64)
	b := ctrl.NewControllerManagedBy(mgr).Named("cluster").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Concurrency, 1)}).
		WatchesRawSource(source.Channel(r.ended, &handler.EnqueueRequestForObject{}))
	h := inNamespace(r.Client, func() client.ObjectList { return &v1.ClusterList{} })
	return namespaceWatches(b, h, predicate.Or[client.Object](specOrAnnotations, imagesPinned),
		predicate.Or[client.Object](machinePredicate, observedPredicate)).Complete(r)
}

// JobEnded reconciles the cluster of a job that ended at once: the run manager's Ended. A full
// queue drops it, and the cluster's resync reconciles it later.
func (r *ClusterReconciler) JobEnded(key client.ObjectKey, _ error) {
	select {
	case r.ended <- event.GenericEvent{Object: &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}}:
	default:
	}
}

// observedPredicate passes a change of what the controller read of a Machine's node: the config
// and image it runs, the image its pool gives it, and whether the controller reaches it.
var observedPredicate = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, n := e.ObjectOld.(*v1.Machine), e.ObjectNew.(*v1.Machine)
	return runningConfig(o) != runningConfig(n) || rootHashes(o) != rootHashes(n) || reached(o) != reached(n)
}}

func runningConfig(m *v1.Machine) string {
	if m.Status.Config == nil {
		return ""
	}
	return m.Status.Config.Running + " " + m.Status.Config.Desired
}

func rootHashes(m *v1.Machine) string {
	if m.Status.OS == nil {
		return ""
	}
	return m.Status.OS.RootHash + " " + m.Status.OS.DesiredRootHash
}

// Reconcile builds the namespace's fleet and writes the cluster's members and desired versions.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cluster v1.Cluster
	if err := r.Client.Get(ctx, req.NamespacedName, &cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	objs, err := kube.List(ctx, r.Client, req.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	// The Machines whose pool names the cluster, members or not.
	pools := map[string]string{}
	for _, p := range objs.MachinePools {
		pools[p.Name] = p.Spec.ClusterRef.Name
	}
	machines := map[string]*v1.Machine{}
	for i, m := range objs.Machines {
		if pools[m.Spec.PoolRef.Name] == cluster.Name {
			machines[m.Name] = &objs.Machines[i]
		}
	}
	unpinned := pinned(&objs)
	set, err := objs.Build(ctx, fleet.Options{})
	if err != nil {
		msg := err.Error()
		for _, m := range machines {
			if err := r.machineStatus(ctx, m, nil, "", ReasonBuildFailed, "the namespace's objects build no fleet: "+msg); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.clusterStatus(ctx, &cluster, cluster.Status.Members, metav1.ConditionFalse, ReasonBuildFailed, msg)
	}
	fc, err := set.Cluster(cluster.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	var members []v1.ClusterMember
	var runMembers []runs.Member
	var failed []string
	var result ctrl.Result
	secrets := secretsourcekube.New(ctx, r.SecretReader, req.Namespace)
	for _, name := range fc.NodeNames() {
		p := fc.Pool(name)
		members = append(members, v1.ClusterMember{Name: name, Pool: p.Name, Address: p.Spec.Machines[name].Address})
		var version, reason, msg, rootHash string
		if nc, err := fc.Node(name); err != nil {
			reason, msg = ReasonNodeConfigFailed, err.Error()
		} else {
			version, reason, msg = desired(nc, secrets)
			// The fleet set reads each image once, so the nodes of a pool share one read.
			md, err := nc.Resolve()
			if err != nil {
				// The registry may answer later; the Machine keeps the root hash it has.
				ctrl.LoggerFrom(ctx).Info("the image of a node's pool cannot be read", "node", name, "error", err.Error())
				result.RequeueAfter = readRetry
			}
			rootHash = md.RootHash
		}
		switch reason {
		case ReasonNodeConfigFailed:
			failed = append(failed, msg)
		case ReasonSecretSources:
			result.RequeueAfter = readRetry
		}
		rm := runs.Member{Name: name, Locked: p.Spec.Machines[name].Locked, DesiredConfig: version, DesiredImage: rootHash}
		if m, ok := machines[name]; ok {
			rm.Reached = reached(m)
			if m.Status.Config != nil {
				rm.Config = m.Status.Config.Running
			}
			if m.Status.OS != nil {
				rm.Image = m.Status.OS.RootHash
			}
			rm.Observed = r.Observations.At(client.ObjectKeyFromObject(m), rm.Config, rm.Image)
		}
		runMembers = append(runMembers, rm)
		// A Machine of the pool's inline machines that the MachinePool reconciler has not created
		// yet gets its status once it has.
		if m, ok := machines[name]; ok {
			delete(machines, name)
			if err := r.machineStatus(ctx, m, &version, rootHash, reason, msg); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	// Left are Machines that are no node of the cluster, such as one its pool no longer lists.
	for _, m := range machines {
		if err := r.machineStatus(ctx, m, nil, "", ReasonNotInCluster, fmt.Sprintf("the machine is no node of cluster %s", cluster.Name)); err != nil {
			return ctrl.Result{}, err
		}
	}
	if len(failed) > 0 {
		err = r.clusterStatus(ctx, &cluster, members, metav1.ConditionFalse, ReasonNodeConfigFailed, strings.Join(failed, "; "))
	} else {
		err = r.clusterStatus(ctx, &cluster, members, metav1.ConditionTrue, ReasonBuilt, "the fleet builds, and so does each node's config")
	}
	// controller-runtime ignores the result of a reconcile that returns an error.
	if err != nil || r.Runs == nil {
		return result, err
	}
	switch {
	case len(failed) > 0:
		// A cluster whose nodes' config does not build runs nothing; Ready says why.
		return result, r.runConditions(ctx, &cluster, metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse,
			Reason: ReasonNodeConfigFailed, Message: "the config of some nodes does not build"})
	case len(unpinned) > 0:
		// A pin of the images changes the Fleet's status, which reconciles the cluster again.
		return result, r.runConditions(ctx, &cluster, metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse,
			Reason: ReasonImagesNotPinned, Message: fmt.Sprintf("the images %s are pinned to no digest yet; the Fleet's %s condition says why", strings.Join(unpinned, ", "), ConditionImagesPinned)})
	}
	dc := deliver.NewCluster(set, fc, nil, secrets)
	after, err := r.decide(ctx, &cluster, &objs.Fleets[0], dc, runMembers)
	if err != nil {
		return ctrl.Result{}, err
	}
	if after > 0 && (result.RequeueAfter == 0 || after < result.RequeueAfter) {
		result.RequeueAfter = after
	}
	return result, nil
}

// decide decides what the controller does about the cluster's runs, does it, and writes the
// Progressing and Initialized conditions. It returns how soon to look at the cluster again.
func (r *ClusterReconciler) decide(ctx context.Context, c *v1.Cluster, f *v1.Fleet, dc *deliver.Cluster, members []runs.Member) (time.Duration, error) {
	key := client.ObjectKeyFromObject(c)
	s := runs.State{Paused: f.Spec.Paused || c.Spec.Paused, Members: members, Target: runs.TargetOf(members),
		Abandoned: c.Annotations[AnnotationAbandonRun], Now: time.Now(), RetryAfter: r.RetryAfter}
	// The record past the cache: the one a job that just ended saved last.
	var now v1.Cluster
	if err := r.SecretReader.Get(ctx, key, &now); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	last, _, err := enginekube.Record(now.Status.Run)
	if err != nil {
		return 0, err
	}
	s.Last = last
	if now.Status.Run != nil {
		s.LastTarget = now.Status.Run.Target
	}
	if job, ok := r.Runs.Active(key); ok {
		s.Active = &job
	}
	at, lastErr := r.Runs.Last(key)
	s.Attempt = attemptOf(at, lastErr)
	var initialized metav1.Condition
	s.BringUp, initialized = r.bringUp(ctx, f, dc)
	// An unknown desired value changes the target, which would stop a run that is not stale, or
	// start one for a node whose image or config may not drift at all.
	if unknown := desiredUnknown(members); len(unknown) > 0 {
		p := metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: ReasonDesiredUnknown,
			Message: fmt.Sprintf("the desired image or config of %s is not known yet; the controller decides once it is", strs.And(unknown))}
		if s.Active != nil {
			p.Status, p.Reason = metav1.ConditionTrue, runs.ReasonRunning
			p.Message = fmt.Sprintf("a run changes the cluster's nodes; the desired image or config of %s is not known yet, so the controller lets it go on", strs.And(unknown))
		}
		return readRetry, r.runConditions(ctx, c, p, initialized)
	}
	d := runs.Decide(s)
	p := metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: d.Reason, Message: d.Message}
	after := time.Duration(0)
	switch d.Action {
	case runs.Start:
		var held *enginekube.HeldError
		if errors.As(lastErr, &held) && time.Since(at) < r.LeaseRetry {
			p.Reason, p.Message = ReasonLeaseHeld, held.Error()+"; the controller tries again"
			after = r.LeaseRetry - time.Since(at)
			break
		}
		if !r.Runs.Run(key, d.Job) {
			after = startRetry
			break
		}
		p.Status = metav1.ConditionTrue
	case runs.Stop:
		r.Runs.Stop(key)
		p.Status = metav1.ConditionTrue
	case runs.Wait:
		after = d.After
	case runs.Nothing:
		if d.Reason == runs.ReasonRunning {
			p.Status = metav1.ConditionTrue
		}
		after = r.Resync
	}
	return after, r.runConditions(ctx, c, p, initialized)
}

// desiredUnknown are the members whose desired image or config is not known.
func desiredUnknown(members []runs.Member) []string {
	var unknown []string
	for _, m := range members {
		if m.DesiredImage == "" || m.DesiredConfig == "" {
			unknown = append(unknown, m.Name)
		}
	}
	return unknown
}

// attemptOf is the attempt of the job that ended at with err, when it failed before the engine
// saved a record of its run; nil otherwise.
func attemptOf(at time.Time, err error) *runs.Attempt {
	var failed *notStarted
	if !errors.As(err, &failed) {
		return nil
	}
	return &runs.Attempt{At: at, Err: failed.Error(), Degraded: errors.Is(err, engine.ErrDegraded)}
}

// bringUp reports whether the cluster's images declare a bootstrap the secrets store does not
// record, and the Initialized condition that says so.
func (r *ClusterReconciler) bringUp(ctx context.Context, f *v1.Fleet, dc *deliver.Cluster) (bool, metav1.Condition) {
	cond := func(status metav1.ConditionStatus, reason, msg string) metav1.Condition {
		return metav1.Condition{Type: v1.ConditionInitialized, Status: status, Reason: reason, Message: msg}
	}
	store, err := secretstore.Load(ctx, r.SecretReader, f)
	if err != nil {
		return false, cond(metav1.ConditionUnknown, ReasonNoSecrets, err.Error())
	}
	if i := store.Secrets.InitializedOf(dc.Name()); i != nil {
		return false, cond(metav1.ConditionTrue, "Bootstrapped", fmt.Sprintf("the cluster %s was bootstrapped at %s", i.ID, i.At.UTC().Format(time.RFC3339)))
	}
	b, err := dc.Bundle()
	if err != nil {
		return false, cond(metav1.ConditionUnknown, ReasonImagesUnread, err.Error())
	}
	if b == nil || b.Descriptor == nil || b.Descriptor.Bootstrap == nil {
		return false, cond(metav1.ConditionTrue, "NoBootstrap", "the cluster's images declare no bootstrap")
	}
	return true, cond(metav1.ConditionFalse, "NotBootstrapped", "the cluster's images declare a bootstrap, which the secrets store does not record yet")
}

// runConditions sets the conditions of the Cluster at its generation and patches its status.
func (r *ClusterReconciler) runConditions(ctx context.Context, c *v1.Cluster, conds ...metav1.Condition) error {
	before := c.DeepCopy()
	for _, cd := range conds {
		cd.ObservedGeneration = c.Generation
		meta.SetStatusCondition(&c.Status.Conditions, cd)
	}
	return patchStatus(ctx, r.Client, c, client.MergeFrom(before), before.Status, c.Status)
}

// desired is the version of the config nc the controller would deliver to its node, as chalkctl
// computes it: the hash of its documents, their Secret sources resolved by secrets, with every
// Secret value replaced by the hash of that value. Without a version, reason and msg say why; with
// one, reason is ReasonNotObserved.
func desired(nc *fleet.NodeConfig, secrets secretsource.Resolver) (version, reason, msg string) {
	nc, _, err := secretsource.Resolve(nc, secrets, false)
	if err != nil {
		return "", ReasonSecretSources, err.Error()
	}
	e, err := config.Encode(nc.Documents)
	if err != nil {
		return "", ReasonNodeConfigFailed, fmt.Sprintf("node %s: %v", nc.Name, err)
	}
	return e.Version, ReasonNotObserved, ""
}

// machineStatus writes the Machine's desired config version, without version keeping the one it
// has, the root hash of its pool's image, without rootHash keeping the one it has, and its
// UpToDate condition: compared with what the node runs when the version is known, unknown for
// the reason otherwise. m is the Machine the version was computed from; when the
// Machine changed since, the reconcile its change starts writes the status instead.
func (r *ClusterReconciler) machineStatus(ctx context.Context, m *v1.Machine, version *string, rootHash, reason, msg string) error {
	return setMachineStatus(ctx, r.Client, client.ObjectKeyFromObject(m), func(now *v1.Machine) {
		if now.Generation != m.Generation {
			return
		}
		if version != nil {
			if now.Status.Config == nil {
				now.Status.Config = &v1.MachineConfigVersions{}
			}
			now.Status.Config.Desired = *version
		}
		if rootHash != "" {
			if now.Status.OS == nil {
				now.Status.OS = &v1.MachineOS{}
			}
			now.Status.OS.DesiredRootHash = rootHash
		}
		now.Status.ObservedGeneration = now.Generation
		// With the reason NotObserved, setMachineStatus compares the images and versions.
		condition(now, v1.ConditionUpToDate, metav1.ConditionUnknown, reason, msg)
	})
}

// clusterStatus writes the Cluster's members and its Ready condition.
func (r *ClusterReconciler) clusterStatus(ctx context.Context, c *v1.Cluster, members []v1.ClusterMember, status metav1.ConditionStatus, reason, msg string) error {
	before := c.DeepCopy()
	c.Status.ObservedGeneration = c.Generation
	c.Status.Members = members
	meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
		Type: v1.ConditionReady, Status: status, Reason: reason, Message: msg, ObservedGeneration: c.Generation,
	})
	return patchStatus(ctx, r.Client, c, client.MergeFrom(before), before.Status, c.Status)
}

// patchStatus patches the status of obj, unless it is the status before.
func patchStatus(ctx context.Context, c client.Client, obj client.Object, patch client.Patch, before, after any) error {
	if equality.Semantic.DeepEqual(before, after) {
		return nil
	}
	return c.Status().Patch(ctx, obj, patch)
}
