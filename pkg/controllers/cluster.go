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
	// ReasonBuilt: the cluster and the config of each of its nodes could be built.
	ReasonBuilt = "Built"
	// ReasonBuildFailed: the cluster could not be built from its objects.
	ReasonBuildFailed = "BuildFailed"
	// ReasonNotInCluster: the Machine names the cluster but is not one of its nodes, for example
	// because its pool does not list it.
	ReasonNotInCluster = "NotInCluster"
	// ReasonNodeConfigFailed: the config of some of the cluster's nodes could not be built.
	ReasonNodeConfigFailed = "NodeConfigFailed"
	// ReasonNotObserved: the Machine's desired config version is known, but the controller has not
	// read which config the node runs.
	ReasonNotObserved = "NotObserved"
	// ReasonSecretSources: a Secret source in the Machine's config cannot be resolved, so its
	// desired version is unknown. Either the source uses a provider other than kubernetes://, or
	// the Secret or key does not exist in the namespace.
	ReasonSecretSources = "SecretSources"
	// ReasonLeaseHeld: another executor, such as chalkctl --here, holds the cluster's Lease.
	ReasonLeaseHeld = "LeaseHeld"
	// ReasonDesiredUnknown: the desired image or config of a node is unknown, for example because
	// the registry or a Secret source does not answer. Until it is known, the controller neither
	// starts nor stops a run.
	ReasonDesiredUnknown = "DesiredUnknown"
)

// startRetry is how soon the Cluster reconciler tries again after the run manager refused to start
// a job, for example because it was not running yet.
const startRetry = 10 * time.Second

// AnnotationAbandonRun on a Cluster is the ID of an unfinished run, for example one left behind by
// chalkctl, that the operator wants to abandon. The controller treats that run as finished and
// starts a new one.
const AnnotationAbandonRun = "fleet.chalkos.dev/abandon-run"

// readRetry is how soon the Cluster reconciler tries again after it could not resolve a Secret
// source or read a pool's image. It watches neither Secrets nor registries, so this retry is how it
// notices that they have become available.
const readRetry = time.Minute

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools;machines;machineconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=endpoints,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// ClusterReconciler builds a Cluster from the objects that refer to it, including Endpoints, whose
// documents go to every node. It then writes:
//
//   - status.images: the images pinned to digests, which the controller uses to read them.
//   - The cluster's secrets store. For a Cluster without spec.secrets it creates <cluster>-secrets. It
//     adds the materials the images declare, like chalkctl secrets sync.
//   - status.trust: the trust recorded in the store.
//   - status.members: the members, each with the Provision that created its Machine.
//   - In each Machine's status, the desired config version and the root hash of its pool's image.
//
// If a Cluster cannot be built, it is not ready and UpToDate is unknown on its Machines.
//
// If Runs is set, the reconciler also decides about the cluster's runs with runs.Decide, starts and
// stops them, and explains why in the Progressing and Initialized conditions.
//
// A paused Cluster with the release annotation is neither pinned nor built. Its Released condition
// tells whether all its Machines have been let go.
type ClusterReconciler struct {
	Client client.Client
	// SecretReader is the manager's API reader, which bypasses the cache. Reading Secrets through
	// it means the controller needs no permission to list or watch them. It is also used to read
	// the Cluster before writing the secrets store or deciding about a run, when a cached copy may
	// be out of date.
	SecretReader client.Reader
	// Recorder records events: a store created or synced, a moved tag, and images that were
	// resolved again.
	Recorder events.EventRecorder
	// Concurrency is how many Clusters are processed at once. With more than one, a registry that
	// does not answer does not block the other clusters.
	Concurrency int
	// Runs runs the clusters' jobs. If it is nil, no runs are started. Its Ended callback must be
	// JobEnded.
	Runs *runs.Manager[runs.Job]
	// Observations records when the Machine reconciler last read each node.
	Observations *Observations
	// Retry is how soon to try again after a secrets store or image could not be read, or a store
	// could not be synced completely.
	//
	// RetryAfter is how long to wait after a run failed or failed to start.
	//
	// LeaseRetry is how soon to try again when another executor held the cluster's Lease.
	//
	// Resync is how often to check a cluster without a change, to notice nodes that changed on
	// their own and tags that moved.
	Retry, RetryAfter, LeaseRetry, Resync time.Duration

	ended chan event.GenericEvent
	// read stores when the tags of each Cluster's images were last read.
	read sync.Map
	// maintained stores, by Cluster, when the last successful maintenance job of each kind ended,
	// as a map[engine.Kind]time.Time. It is only kept in memory, so pending revocations run again
	// immediately after a restart.
	maintained sync.Map
}

// SetupWithManager registers the reconciler. A Cluster is reconciled when one of these changes:
//
//   - its spec or annotations,
//   - a MachinePool, Machine or Endpoint that refers to it, including a Machine's finalizers and what
//     the controller last read from its node,
//   - any MachineConfig in its namespace, because the Cluster may use it,
//   - an Operation of the cluster is created or deleted, or starts or stops wanting its Lease, so that
//     a new Operation stops a run immediately,
//   - its job has ended.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.ended = make(chan event.GenericEvent, 64)
	return ctrl.NewControllerManagedBy(mgr).Named("cluster").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Concurrency, 1)}).
		For(&v1.Cluster{}, builder.WithPredicates(specOrAnnotations)).
		Watches(&v1.MachinePool{}, handler.EnqueueRequestsFromMapFunc(clusterOf), specChanged).
		Watches(&v1.Machine{}, handler.EnqueueRequestsFromMapFunc(clusterOf),
			builder.WithPredicates(predicate.Or[client.Object](machinePredicate, observedPredicate, finalizersChanged))).
		// An Endpoint, such as a load balancer's address, is part of the config of the cluster's
		// nodes.
		Watches(&v1.Endpoint{}, handler.EnqueueRequestsFromMapFunc(clusterOf), specChanged).
		// A MachineConfig has no status, so every change of it affects the documents.
		Watches(&v1.MachineConfig{}, inNamespace(r.Client, func() client.ObjectList { return &v1.ClusterList{} })).
		Watches(&v1.Operation{}, handler.EnqueueRequestsFromMapFunc(clusterOf), builder.WithPredicates(wantsChanged)).
		WatchesRawSource(source.Channel(r.ended, &handler.EnqueueRequestForObject{})).
		Complete(r)
}

// JobEnded is the run manager's Ended callback. It reconciles the cluster immediately after its job
// has ended, and records when a maintenance job ended successfully. If the queue is full, the event
// is dropped and the cluster is reconciled at its next resync.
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

// maintainedOf returns when the last successful maintenance job of each kind ended for the cluster
// key.
func (r *ClusterReconciler) maintainedOf(key client.ObjectKey) map[engine.Kind]time.Time {
	m, _ := r.maintained.Load(key)
	at, _ := m.(map[engine.Kind]time.Time)
	return at
}

// observedPredicate triggers when a Machine's running or desired config or image changes, or when
// the controller starts or stops reaching its node.
var observedPredicate = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, n := e.ObjectOld.(*v1.Machine), e.ObjectNew.(*v1.Machine)
	return runningConfig(o) != runningConfig(n) || rootHashes(o) != rootHashes(n) || reached(o) != reached(n)
}}

// finalizersChanged triggers when a Machine's finalizers change. A released Cluster becomes
// Released once none of its Machines has the remove finalizer.
var finalizersChanged = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return !slices.Equal(e.ObjectOld.GetFinalizers(), e.ObjectNew.GetFinalizers())
}}

// wantsChanged triggers when an Operation is created or deleted, or when it starts or stops wanting
// its cluster's Lease.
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

// Reconcile pins the Cluster's images, builds it and updates its secrets store. It then writes the
// status of the Cluster and its Machines, and decides about runs.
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
			// A job that was already running when the cluster was paused finishes. No new one
			// starts until the annotation is removed. chalkctl cluster export waits until no job
			// runs before it sets the annotation.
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
	// Build from the Cluster with the images that were just pinned.
	objs.Cluster = *cluster.DeepCopy()
	// All Machines that refer to the cluster, including those that are not members.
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
	// Secrets and registries are not watched. Come back later to read them again, and to check
	// after Resync whether a tag has moved.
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
			// The cluster caches each image it reads, so the nodes of a pool share one read.
			md, err := nc.Resolve()
			if err != nil {
				// The registry may answer later. Until then the Machine keeps its current root
				// hash.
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
			// If a bring-up was stopped before it reported that a replacement had joined, the node
			// has materials but its Machine never gets the Joined condition. The old member would
			// then never be removed.
			rm.Unreported = !rm.Unjoined && replacing[name] && m.Labels[api.LabelProvision] != "" && ranInstalled(m) &&
				!meta.IsStatusConditionTrue(m.Status.Conditions, api.ConditionJoined)
		}
		runMembers = append(runMembers, rm)
		// The Machine may not exist yet if the MachinePool reconciler has still to create it. It
		// gets its status afterwards.
		if m, ok := machines[name]; ok {
			delete(machines, name)
			if err := r.machineStatus(ctx, m, &version, rootHash, reason, msg); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	// Machines that are not nodes of the cluster, for example because their pool does not list
	// them.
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
		// Do not run anything while a node's config cannot be built. The Ready condition explains
		// why.
		return result, r.runConditions(ctx, &cluster, metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse,
			Reason: ReasonNodeConfigFailed, Message: "the config of some nodes does not build"})
	case len(unpinned) > 0:
		// The images are pinned by a later reconcile, when they are read again.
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

// pin updates the pins of c's images with pinImages and returns the ImagesPinned condition. To
// avoid asking the registry in every reconcile, it only does so if
//
// - Resync has passed since the last time,
// - an image is not pinned, or its reference in the spec has changed,
// - or resolve is set.
//
// Otherwise it returns the condition that c already has. objs is used to find the registries, see
// digestOf.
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

// sooner returns the shorter of two requeue intervals. Zero means no interval.
func sooner(a, b time.Duration) time.Duration {
	if a == 0 || (b > 0 && b < a) {
		return b
	}
	return a
}

// trust copies the trust recorded in the secrets store to c's status.trust. If the store could not
// be read, status.trust is not changed.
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

// decide starts or stops the cluster's runs as runs.Decide says, and writes the Progressing and
// Initialized conditions. It returns how soon to look at the cluster again.
func (r *ClusterReconciler) decide(ctx context.Context, c *v1.Cluster, dc *deliver.Cluster, members []runs.Member) (time.Duration, error) {
	key := client.ObjectKeyFromObject(c)
	s := runs.State{Paused: c.Spec.Paused, Members: members, Target: runs.TargetOf(members),
		Abandoned: c.Annotations[AnnotationAbandonRun], Now: time.Now(), RetryAfter: r.RetryAfter, Maintained: r.maintainedOf(key)}
	// Bypass the cache, which may not have the record of a job that just ended.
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
	// An unknown desired value would change the run's target. That could stop a run that is still
	// valid, or start one for a node that has not drifted. A queued Operation must still stop the
	// run.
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

// desiredUnknown returns the names of the members whose desired image or config is unknown.
func desiredUnknown(members []runs.Member) []string {
	var unknown []string
	for _, m := range members {
		if m.DesiredImage == "" || m.DesiredConfig == "" {
			unknown = append(unknown, m.Name)
		}
	}
	return unknown
}

// attemptOf returns the attempt of a job that failed with err before the engine saved a record of
// its run, or nil for any other job. at is when the job ended.
func attemptOf(at time.Time, err error) *runs.Attempt {
	var failed *notStarted
	if !errors.As(err, &failed) {
		return nil
	}
	return &runs.Attempt{At: at, Err: failed.Error(), Generation: failed.generation, Degraded: errors.Is(err, engine.ErrDegraded)}
}

// bringUp reports whether the cluster needs a bring-up. That is the case if its images declare a
// bootstrap and either the secrets store does not record one, or a member still has to join. An
// example of the latter is a node that was installed after the bootstrap.
//
// It also returns the store's secrets, or nil if they could not be read, and the Initialized
// condition, which tells whether the store records the bootstrap.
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
		// Joins are part of a bootstrap. Without one, it is normal that a node has no materials.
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

// replacements returns the names of the members in the namespace that replace another member of
// their Provision.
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

// runConditions sets conditions on the Cluster for its current generation and patches its status.
func (r *ClusterReconciler) runConditions(ctx context.Context, c *v1.Cluster, conds ...metav1.Condition) error {
	before := c.DeepCopy()
	for _, cd := range conds {
		cd.ObservedGeneration = c.Generation
		meta.SetStatusCondition(&c.Status.Conditions, cd)
	}
	return patchStatus(ctx, r.Client, c, client.MergeFrom(before), before.Status, c.Status)
}

// desired returns the version of the config that the controller would deliver to the node. Like in
// chalkctl, this is the hash of its documents after resolving their Secret sources, with every
// Secret value replaced by its hash. If there is no version, reason and msg explain why. Otherwise
// reason is ReasonNotObserved.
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

// machineStatus writes the desired config version, the desired root hash and the UpToDate condition
// to the Machine's status. A nil version or an empty rootHash keeps the current value. If the
// desired version is known, UpToDate compares it with what the node runs. Otherwise it is unknown
// with the given reason.
//
// m is the Machine the version was computed from. If the Machine has changed since, nothing is
// written, because that change triggers another reconcile.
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
		// If the reason is NotObserved, setMachineStatus replaces this with a comparison of images
		// and versions.
		condition(now, v1.ConditionUpToDate, metav1.ConditionUnknown, reason, msg)
	})
}

// readyCondition returns a Cluster's Ready condition.
func readyCondition(status metav1.ConditionStatus, reason, msg string) metav1.Condition {
	return metav1.Condition{Type: v1.ConditionReady, Status: status, Reason: reason, Message: msg}
}

// clusterStatus writes c's status, including the images and trust that the reconcile already set in
// c, together with members and conds. before is the Cluster before the reconcile. It records an
// event when a tag has moved, and removes AnnotationResolveImages once the images have been
// resolved.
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
	// Keep the annotation if an image could not be read, so that the next reconcile tries again. The
	// patch updates c, which may now have an annotation that was added during this reconcile. Only
	// before shows whether this reconcile has resolved the images.
	if _, resolve := before.Annotations[AnnotationResolveImages]; resolve && images.Reason != ReasonImagesUnread {
		return r.resolved(ctx, c)
	}
	return nil
}

// patchStatus patches the status of obj if after differs from before.
func patchStatus(ctx context.Context, c client.Client, obj client.Object, patch client.Patch, before, after any) error {
	if equality.Semantic.DeepEqual(before, after) {
		return nil
	}
	return c.Status().Patch(ctx, obj, patch)
}
