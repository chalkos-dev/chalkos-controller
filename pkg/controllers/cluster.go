package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
	"github.com/chalkos-dev/chalkos/pkg/sdk/secretsource"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/runrecord"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// Reasons of the conditions the Cluster reconciler sets.
const (
	// ReasonBuilt: the cluster's objects build it, and each of its nodes a config.
	ReasonBuilt = "Built"
	// ReasonBuildFailed: the cluster's objects do not build it.
	ReasonBuildFailed = "BuildFailed"
	// ReasonNotInCluster: a Machine that names the cluster is no node of it, as when its pool no
	// longer lists it.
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
// resolve or a pool's image cannot be read. The Cluster reconciler watches neither Secrets nor
// registries, so a Secret created later reaches the desired version this way, and an image that
// answers later the desired root hash.
const readRetry = time.Minute

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools;machines;machineconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=endpoints,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// ClusterReconciler builds a Cluster from the objects that name it and writes what it gives: the
// images pinned to digests in the Cluster's status.images, which the controller reads the images
// by; the cluster's secrets store, which it creates as <cluster>-secrets for a Cluster without
// spec.secrets and keeps in step with the materials its images declare, as chalkctl secrets sync
// does; the trust the store records in status.trust; the members in status.members, each with
// the Provision that made its Machine; and each member's desired config version and the root hash
// of its pool's image in its Machine's status. The objects include the Endpoint objects that name
// the Cluster, whose documents every node gets. A Cluster that does not build is not ready, and
// the UpToDate condition of its Machines unknown.
// With Runs, it decides the cluster's runs with runs.Decide, starts and stops them, and says why
// in the Progressing and Initialized conditions.
// A paused Cluster with the release annotation is neither pinned nor built: its Released
// condition says whether every Machine let go.
type ClusterReconciler struct {
	Client client.Client
	// SecretReader reads the Secrets that kubernetes://<secret>/<key> sources name, one Get each,
	// the secrets store, and the Cluster right before a write of its store and to read its run
	// record: the manager's API reader, past the cache, so the controller neither lists nor
	// watches the namespace's Secrets, and decides from the record a job that just ended saved.
	SecretReader client.Reader
	// Recorder records a store created or synced, a tag that moved and images resolved again.
	Recorder events.EventRecorder
	// Concurrency is how many Clusters it works on at once, so that a registry that does not
	// answer holds up one worker, not every cluster.
	Concurrency int
	// Runs runs the clusters' jobs; nil starts none. Its Ended is JobEnded.
	Runs *runs.Manager[runs.Job]
	// Observations are when the Machine reconciler last read each node.
	Observations *Observations
	// Retry is how soon it tries again a secrets store or an image it could not read, or a store
	// it could not sync in full; RetryAfter how long a failed run, or one that failed to start,
	// waits before it is tried again; LeaseRetry how soon a cluster whose Lease another executor
	// held is tried again; Resync how often a cluster is looked at again without a change, for a
	// node that changed by itself or a tag that moved.
	Retry, RetryAfter, LeaseRetry, Resync time.Duration

	ended chan event.GenericEvent
	// read is when the reconciler last read the tags of each Cluster's images.
	read sync.Map
	// maintained is when each Cluster's last maintenance job of each kind ended without an
	// error, a map[engine.Kind]time.Time by its key. It lives in memory: after a restart, the
	// pending revocations run again at once.
	maintained sync.Map
}

// SetupWithManager registers the reconciler. It runs for a Cluster when its spec or annotations
// change; when a MachinePool or Machine that names it changes, a Machine whose node the
// controller read anew, or a Machine's finalizers; when any MachineConfig of its namespace
// changes, since its files may name it; when an Operation of it is created or deleted, or starts or stops wanting its Lease, so a
// new Operation stops a run at once; and when its job ended.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.ended = make(chan event.GenericEvent, 64)
	return ctrl.NewControllerManagedBy(mgr).Named("cluster").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Concurrency, 1)}).
		For(&v1.Cluster{}, builder.WithPredicates(specOrAnnotations)).
		Watches(&v1.MachinePool{}, handler.EnqueueRequestsFromMapFunc(clusterOf), specChanged).
		Watches(&v1.Machine{}, handler.EnqueueRequestsFromMapFunc(clusterOf),
			builder.WithPredicates(predicate.Or[client.Object](machinePredicate, observedPredicate, finalizersChanged))).
		// An Endpoint object is a document of its cluster's nodes, such as a load balancer's address.
		Watches(&v1.Endpoint{}, handler.EnqueueRequestsFromMapFunc(clusterOf), specChanged).
		// A MachineConfig has no status, so each change is one of its documents.
		Watches(&v1.MachineConfig{}, inNamespace(r.Client, func() client.ObjectList { return &v1.ClusterList{} })).
		Watches(&v1.Operation{}, handler.EnqueueRequestsFromMapFunc(clusterOf), builder.WithPredicates(wantsChanged)).
		WatchesRawSource(source.Channel(r.ended, &handler.EnqueueRequestForObject{})).
		Complete(r)
}

// JobEnded reconciles the cluster of a job that ended at once: the run manager's Ended. A full
// queue drops it, and the cluster's resync reconciles it later. It notes when a maintenance job
// ended without an error.
func (r *ClusterReconciler) JobEnded(key client.ObjectKey, job runs.Job, err error) {
	if err == nil && (job.Kind == runs.KindRenew || job.Kind == runs.KindRevocations) {
		m := maps.Clone(r.maintainedOf(key))
		if m == nil {
			m = map[engine.Kind]time.Time{}
		}
		m[job.Kind] = time.Now()
		r.maintained.Store(key, m)
	}
	select {
	case r.ended <- event.GenericEvent{Object: &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}}:
	default:
	}
}

// maintainedOf is when the cluster key's last maintenance job of each kind ended without an
// error.
func (r *ClusterReconciler) maintainedOf(key client.ObjectKey) map[engine.Kind]time.Time {
	m, _ := r.maintained.Load(key)
	at, _ := m.(map[engine.Kind]time.Time)
	return at
}

// observedPredicate passes a change of what the controller read of a Machine's node: the config
// and image it runs, the image its pool gives it, and whether the controller reaches it.
var observedPredicate = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, n := e.ObjectOld.(*v1.Machine), e.ObjectNew.(*v1.Machine)
	return runningConfig(o) != runningConfig(n) || rootHashes(o) != rootHashes(n) || reached(o) != reached(n)
}}

// finalizersChanged passes a change of a Machine's finalizers: a released Cluster is Released once
// no Machine of it holds the remove finalizer.
var finalizersChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return !slices.Equal(e.ObjectOld.GetFinalizers(), e.ObjectNew.GetFinalizers())
}}

// wantsChanged passes an Operation created or deleted, and a change of whether it wants its
// cluster's Lease.
var wantsChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return ops.Wants(ops.OpOf(e.ObjectOld.(*v1.Operation))) != ops.Wants(ops.OpOf(e.ObjectNew.(*v1.Operation)))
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

// Reconcile pins the Cluster's images, builds it, keeps its secrets store and writes its status
// and the desired versions of its Machines, then decides its runs.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cluster v1.Cluster
	if err := r.Client.Get(ctx, req.NamespacedName, &cluster); err != nil {
		if apierrors.IsNotFound(err) {
			r.read.Delete(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := cluster.DeepCopy()
	if releaseAsked(&cluster) {
		var machines v1.MachineList
		if err := r.Client.List(ctx, &machines, client.InNamespace(req.Namespace)); err != nil {
			return ctrl.Result{}, err
		}
		var holding []string
		for _, m := range machines.Items {
			if m.Spec.ClusterRef.Name == cluster.Name && controllerutil.ContainsFinalizer(&m, FinalizerRemove) {
				holding = append(holding, m.Name)
			}
		}
		cond, stop := releaseStatus(&cluster, holding)
		cond.ObservedGeneration = cluster.Generation
		meta.SetStatusCondition(&cluster.Status.Conditions, *cond)
		if stop {
			// A job the cluster ran when it was paused goes on to its end; the controller starts
			// none until the annotation goes. chalkctl cluster export waits until no job runs
			// before it asks for the release.
			return ctrl.Result{}, patchStatus(ctx, r.Client, &cluster, client.MergeFrom(before), before.Status, cluster.Status)
		}
	} else if meta.RemoveStatusCondition(&cluster.Status.Conditions, v1.ConditionReleased) {
		if err := patchStatus(ctx, r.Client, &cluster, client.MergeFrom(before), before.Status, cluster.Status); err != nil {
			return ctrl.Result{}, err
		}
		before = cluster.DeepCopy()
	}
	objs, err := kube.List(ctx, r.Client, req.Namespace, cluster.Name)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	_, resolve := cluster.Annotations[AnnotationResolveImages]
	objs.Cluster = cluster
	images := r.pin(ctx, &cluster, objs, resolve)
	// The Cluster as this reconcile pinned it.
	objs.Cluster = *cluster.DeepCopy()
	// The Machines that name the cluster, members or not.
	machines := map[string]*v1.Machine{}
	for i, m := range objs.Machines {
		machines[m.Name] = &objs.Machines[i]
	}
	unpinned := pinned(&objs)
	fc, buildErr := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, r.SecretReader, &objs.Cluster)})
	st, err := r.secrets(ctx, &cluster, fc)
	if errors.Is(err, errRetry) {
		// The next reconcile reads the Cluster and its store again.
		return ctrl.Result{RequeueAfter: r.Retry}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}
	r.trust(ctx, &cluster, st)
	// The Cluster reconciler watches neither Secrets nor registries: it reads them again after a
	// while, and each tag again after Resync, to tell whether it moved.
	var result ctrl.Result
	switch {
	case st.unread || images.Reason == ReasonImagesUnread:
		result.RequeueAfter = r.Retry
	case len(cluster.Spec.Images) > 0:
		result.RequeueAfter = r.Resync
	}
	conds := []metav1.Condition{images, st.cond}
	if buildErr != nil {
		msg := buildErr.Error()
		for _, m := range machines {
			if err := r.machineStatus(ctx, m, nil, "", ReasonBuildFailed, "the cluster's objects do not build it: "+msg); err != nil {
				return ctrl.Result{}, err
			}
		}
		conds = append(conds, readyCondition(metav1.ConditionFalse, ReasonBuildFailed, msg))
		return result, r.clusterStatus(ctx, before, &cluster, cluster.Status.Members, conds...)
	}
	replacing, err := replacements(ctx, r.Client, req.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	var members []v1.ClusterMember
	var runMembers []runs.Member
	var failed []string
	secrets := secretsourcekube.New(ctx, r.SecretReader, req.Namespace)
	for _, name := range fc.NodeNames() {
		p := fc.Pool(name)
		member := v1.ClusterMember{Name: name, Pool: p.Name, Address: p.Spec.Machines[name].Address}
		if m, ok := machines[name]; ok {
			member.Provision = m.Labels[api.LabelProvision]
		}
		members = append(members, member)
		var version, reason, msg, rootHash string
		if nc, err := fc.Node(name); err != nil {
			reason, msg = ReasonNodeConfigFailed, err.Error()
		} else {
			version, reason, msg = desired(nc, secrets)
			// The cluster reads each image once, so the nodes of a pool share one read.
			md, err := nc.Resolve()
			if err != nil {
				// The registry may answer later; the Machine keeps the root hash it has.
				ctrl.LoggerFrom(ctx).Info("the image of a node's pool cannot be read", "node", name, "error", err.Error())
				result.RequeueAfter = sooner(result.RequeueAfter, readRetry)
			}
			rootHash = md.RootHash
		}
		switch reason {
		case ReasonNodeConfigFailed:
			failed = append(failed, msg)
		case ReasonSecretSources:
			result.RequeueAfter = sooner(result.RequeueAfter, readRetry)
		}
		rm := runs.Member{Name: name, Locked: p.Spec.Machines[name].Locked, DesiredConfig: version, DesiredImage: rootHash}
		if m, ok := machines[name]; ok {
			rm.Reached = reached(m)
			if m.Status.Config != nil {
				rm.Config = m.Status.Config.Running
			}
			if mos := m.Status.OS; mos != nil {
				rm.Image = mos.RootHash
				if mos.CertificateRenewAt != nil {
					rm.RenewAt = mos.CertificateRenewAt.Time
				}
			}
			read := r.Observations.Of(m, rm.Config, rm.Image)
			rm.Observed, rm.Unjoined = read.At, read.Unjoined
			// A replacement whose report a stopped bring-up lost holds materials but never gets
			// Joined from the normal path, and its old member would stay.
			rm.Unreported = !rm.Unjoined && replacing[name] && m.Labels[api.LabelProvision] != "" && ranInstalled(m) &&
				!meta.IsStatusConditionTrue(m.Status.Conditions, api.ConditionJoined)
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
		conds = append(conds, readyCondition(metav1.ConditionFalse, ReasonNodeConfigFailed, strings.Join(failed, "; ")))
	} else {
		conds = append(conds, readyCondition(metav1.ConditionTrue, ReasonBuilt, "the cluster builds, and so does each node's config"))
	}
	err = r.clusterStatus(ctx, before, &cluster, members, conds...)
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
		// The reconcile that reads the images again pins them.
		return result, r.runConditions(ctx, &cluster, metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse,
			Reason: ReasonImagesNotPinned, Message: fmt.Sprintf("the images %s are pinned to no digest yet; the %s condition says why", strings.Join(unpinned, ", "), ConditionImagesPinned)})
	}
	dc := deliver.NewCluster(fc, nil, secrets)
	after, err := r.decide(ctx, &cluster, dc, runMembers)
	if err != nil {
		return ctrl.Result{}, err
	}
	if after > 0 {
		result.RequeueAfter = sooner(result.RequeueAfter, after)
	}
	return result, nil
}

// pin pins c's images as pinImages does, reading each tag as digestOf does for objs, and returns
// the ImagesPinned condition. It reads the tags of the images again once Resync passed since it
// last did, when an image is pinned to no digest or to another reference than its spec gives, and
// when resolve is set; otherwise it keeps the pins and the condition c has, so a reconcile reads
// no registry for them.
func (r *ClusterReconciler) pin(ctx context.Context, c *v1.Cluster, objs kube.Objects, resolve bool) metav1.Condition {
	key := client.ObjectKeyFromObject(c)
	now := time.Now()
	cond := meta.FindStatusCondition(c.Status.Conditions, ConditionImagesPinned)
	at, ok := r.read.Load(key)
	due := resolve || !ok || now.Sub(at.(time.Time)) >= r.Resync || cond == nil || cond.Reason == ReasonImagesUnread ||
		len(c.Status.Images) != len(c.Spec.Images)
	for n, img := range c.Spec.Images {
		due = due || c.Status.Images[n].Reference != img.Source.OCI
	}
	if !due {
		return *cond
	}
	r.read.Store(key, now)
	return pinImages(ctx, c, resolve, now, func(ref string) (string, error) { return digestOf(ctx, r.SecretReader, objs, ref) })
}

// sooner is the sooner of two requeue intervals, of which zero is none.
func sooner(a, b time.Duration) time.Duration {
	if a == 0 || (b > 0 && b < a) {
		return b
	}
	return a
}

// trust writes into c's status.trust the trust the secrets store records, as st read it. A store
// it did not read keeps the trust c has.
func (r *ClusterReconciler) trust(ctx context.Context, c *v1.Cluster, st stored) {
	if st.secrets == nil {
		return
	}
	t, err := secretsourcekube.TrustStatus(*st.secrets, st.declarations)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "read the trust the secrets store records")
		return
	}
	c.Status.Trust = t
}

// decide decides what the controller does about the cluster's runs, does it, and writes the
// Progressing and Initialized conditions. It returns how soon to look at the cluster again.
func (r *ClusterReconciler) decide(ctx context.Context, c *v1.Cluster, dc *deliver.Cluster, members []runs.Member) (time.Duration, error) {
	key := client.ObjectKeyFromObject(c)
	s := runs.State{Paused: c.Spec.Paused, Members: members, Target: runs.TargetOf(members),
		Abandoned: c.Annotations[AnnotationAbandonRun], Now: time.Now(), RetryAfter: r.RetryAfter, Maintained: r.maintainedOf(key)}
	// The record past the cache: the one a job that just ended saved last.
	var now v1.Cluster
	if err := (runrecord.Reader{Reader: r.SecretReader}).Get(ctx, key, &now); err != nil {
		return 0, client.IgnoreNotFound(err)
	}
	last, _, err := enginekube.Record(now.Status.Run)
	if err != nil {
		return 0, err
	}
	s.Last, s.Generation = last, now.Generation
	if now.Status.Run != nil {
		s.LastTarget = now.Status.Run.Target
	}
	if job, ok := r.Runs.Active(key); ok {
		s.Active = &job
	}
	at, lastErr := r.Runs.Last(key)
	s.Attempt = attemptOf(at, lastErr)
	var opList v1.OperationList
	if err := r.Client.List(ctx, &opList, client.InNamespace(c.Namespace)); err != nil {
		return 0, err
	}
	queued := make([]ops.Op, 0, len(opList.Items))
	for i := range opList.Items {
		queued = append(queued, ops.OpOf(&opList.Items[i]))
	}
	s.Queued = ops.Queued(queued, c.Name)
	var (
		initialized metav1.Condition
		secrets     *clustersecrets.Secrets
	)
	s.BringUp, secrets, initialized = r.bringUp(ctx, c, dc, members)
	if secrets != nil {
		for _, p := range secrets.PendingRevocations {
			s.Pending = append(s.Pending, p.Name)
		}
		s.Renews = (&runsetup.Setup{Cluster: dc, Secrets: secrets}).Renews()
	}
	// An unknown desired value changes the target, which would stop a run that is not stale, or
	// start one for a node whose image or config may not drift at all. A queued Operation stops
	// the run all the same.
	if unknown := desiredUnknown(members); len(unknown) > 0 && s.Queued == "" {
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
	return &runs.Attempt{At: at, Err: failed.Error(), Generation: failed.generation, Degraded: errors.Is(err, engine.ErrDegraded)}
}

// bringUp reports whether the cluster's images declare a bootstrap the secrets store does not
// record, or one it records while a member the controller reaches holds no materials, as a node
// installed after the bootstrap does until it joins; and the Initialized condition that says
// whether the store records the bootstrap. It returns the store's secrets too; nil when it could
// not read them.
func (r *ClusterReconciler) bringUp(ctx context.Context, c *v1.Cluster, dc *deliver.Cluster, members []runs.Member) (bool, *clustersecrets.Secrets, metav1.Condition) {
	cond := func(status metav1.ConditionStatus, reason, msg string) metav1.Condition {
		return metav1.Condition{Type: v1.ConditionInitialized, Status: status, Reason: reason, Message: msg}
	}
	store, err := secretsourcekube.LoadStore(ctx, r.SecretReader, c)
	if err != nil {
		return false, nil, cond(metav1.ConditionUnknown, ReasonNoSecrets, err.Error())
	}
	secrets := &store.Secrets
	if i := store.Secrets.Initialized; i != nil {
		bootstrapped := cond(metav1.ConditionTrue, "Bootstrapped", fmt.Sprintf("the cluster %s was bootstrapped at %s", i.ID, i.At.UTC().Format(time.RFC3339)))
		joins := slices.ContainsFunc(members, func(m runs.Member) bool { return m.Reached && !m.Locked && (m.Unjoined || m.Unreported) })
		if !joins {
			return false, secrets, bootstrapped
		}
		// Only a bootstrap declares joins; a node of images without one holds no materials.
		b, err := dc.Bundle()
		return err == nil && b != nil && b.Descriptor != nil && b.Descriptor.Bootstrap != nil, secrets, bootstrapped
	}
	b, err := dc.Bundle()
	if err != nil {
		return false, secrets, cond(metav1.ConditionUnknown, ReasonImagesUnread, err.Error())
	}
	if b == nil || b.Descriptor == nil || b.Descriptor.Bootstrap == nil {
		return false, secrets, cond(metav1.ConditionTrue, "NoBootstrap", "the cluster's images declare no bootstrap")
	}
	return true, secrets, cond(metav1.ConditionFalse, "NotBootstrapped", "the cluster's images declare a bootstrap, which the secrets store does not record yet")
}

// replacements are the members the Provisions of the namespace provision as replacements of
// another member.
func replacements(ctx context.Context, c client.Client, ns string) (map[string]bool, error) {
	var l api.ProvisionList
	if err := c.List(ctx, &l, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, p := range l.Items {
		for _, m := range p.Status.Members {
			if m.Replaces != "" {
				out[m.Name] = true
			}
		}
	}
	return out, nil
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

// readyCondition is a Cluster's Ready condition.
func readyCondition(status metav1.ConditionStatus, reason, msg string) metav1.Condition {
	return metav1.Condition{Type: v1.ConditionReady, Status: status, Reason: reason, Message: msg}
}

// clusterStatus writes c's members and conditions at its generation, with the images and trust
// the reconcile set in c already, over its status before. It records a tag that moved anew, and
// once the images are resolved again on request, removes AnnotationResolveImages.
func (r *ClusterReconciler) clusterStatus(ctx context.Context, before, c *v1.Cluster, members []v1.ClusterMember, conds ...metav1.Condition) error {
	c.Status.ObservedGeneration = c.Generation
	c.Status.Members = members
	for _, cd := range conds {
		cd.ObservedGeneration = c.Generation
		meta.SetStatusCondition(&c.Status.Conditions, cd)
	}
	images := meta.FindStatusCondition(c.Status.Conditions, ConditionImagesPinned)
	if was := meta.FindStatusCondition(before.Status.Conditions, ConditionImagesPinned); images.Reason == ReasonTagMoved && (was == nil || was.Message != images.Message) {
		r.Recorder.Eventf(c, nil, corev1.EventTypeWarning, "TagMoved", "PinImages", "%s", images.Message)
	}
	if err := patchStatus(ctx, r.Client, c, client.MergeFrom(before), before.Status, c.Status); err != nil {
		return err
	}
	// A resolve that could not read every image is asked for again by the annotation it keeps.
	if _, resolve := c.Annotations[AnnotationResolveImages]; resolve && images.Reason != ReasonImagesUnread {
		return r.resolved(ctx, c)
	}
	return nil
}

// patchStatus patches the status of obj, unless it is the status before.
func patchStatus(ctx context.Context, c client.Client, obj client.Object, patch client.Patch, before, after any) error {
	if equality.Semantic.DeepEqual(before, after) {
		return nil
	}
	return c.Status().Patch(ctx, obj, patch)
}
