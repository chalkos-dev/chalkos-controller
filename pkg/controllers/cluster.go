package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/secretsource"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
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
)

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
// Cluster not ready, and the UpToDate condition of its Machines unknown.
type ClusterReconciler struct {
	Client client.Client
	// SecretReader reads the Secrets that kubernetes://<secret>/<key> sources name, one Get each:
	// the manager's API reader, past the cache, so the controller neither lists nor watches the
	// namespace's Secrets.
	SecretReader client.Reader
	// Concurrency is how many Clusters it works on at once, so that a registry that does not
	// answer holds up one worker, not every cluster.
	Concurrency int
}

// SetupWithManager registers the reconciler. It runs for every Cluster of a namespace when any
// fleet object of the namespace changes, since each can change every cluster's nodes and their
// documents, and whether the namespace builds at all.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).Named("cluster").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Concurrency, 1)})
	return namespaceWatches(b, inNamespace(r.Client, func() client.ObjectList { return &v1.ClusterList{} })).Complete(r)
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
	if err != nil {
		return ctrl.Result{}, err
	}
	return result, nil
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
