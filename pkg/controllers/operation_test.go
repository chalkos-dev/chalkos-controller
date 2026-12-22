package controllers_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// onC refers to the cluster c, which installCluster creates.
var onC = v1.LocalRef{Name: "c"}

// restingCluster creates the cluster c in ns with one installed node n1 that already runs its
// desired config and image. No run starts, so only the Operation does something.
func restingCluster(t *testing.T, ns string) {
	t.Helper()
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, false)
	atRest(t, ns)
}

// restingDocs returns the documents that installCluster gives its node for the image tag.
func restingDocs(tag string) string {
	return nodetest.SystemDisk + "---\n" + nodetest.Network + "---\n" + nodetest.InsecureRegistry(tag)
}

// atRest waits until the cluster c is up to date without a run. A run would compete with the test's
// Operation for the Lease.
func atRest(t *testing.T, ns string) {
	t.Helper()
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonUpToDate, ""))
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil || cl.Status.Run != nil {
		t.Fatalf("the cluster ran: %+v, %v", cl.Status.Run, err)
	}
}

// phaseOf checks the phase of the Operation name and the reason of its Progressing condition.
func phaseOf(t *testing.T, ns, name string, phase v1.OperationPhase, reason string) func() error {
	return func() error {
		var o v1.Operation
		if err := get(t, ns, name, &o); err != nil {
			return err
		}
		p := meta.FindStatusCondition(o.Status.Conditions, v1.ConditionProgressing)
		if o.Status.Phase != phase || p == nil || p.Reason != reason {
			return fmt.Errorf("phase %q, Progressing %+v", o.Status.Phase, p)
		}
		return nil
	}
}

// storeOf reads the store of the cluster c.
func storeOf(t *testing.T, ns string) clustersecrets.Secrets {
	t.Helper()
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil {
		t.Fatal(err)
	}
	st, err := secretsourcekube.LoadStore(t.Context(), k8sClient, &cl)
	if err != nil {
		t.Fatal(err)
	}
	return st.Secrets
}

// leaseAtEnd stores who held the cluster's Lease when the OpRunner first wrote an Operation as
// Succeeded or Failed, or "" if nobody did. The key is <namespace>/<name>.
var leaseAtEnd sync.Map

// released is the state of an Operation and its Machine when the job released the cluster's Lease:
// the material versions and, for a disrupt Operation, the reason of the Machine's Disruption
// condition.
type released struct {
	materials  []v1.MaterialVersion
	disruption string
}

// atRelease stores the state of an Operation at each release of the cluster's Lease. The key is
// <namespace>/<name>.
var atRelease = struct {
	sync.Mutex
	m map[string][]released
}{m: map[string][]released{}}

// endsWatched is the OpRunner's client. It fills leaseAtEnd on status writes and atRelease when a
// Lease is released.
type endsWatched struct{ client.Client }

func (c endsWatched) Status() client.SubResourceWriter {
	return statusWatched{SubResourceWriter: c.Client.Status()}
}

// Update records the state of the Operation and its Machine right before the job releases the
// cluster's Lease.
func (c endsWatched) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	if l, ok := obj.(*coordinationv1.Lease); ok && l.Spec.HolderIdentity == nil {
		var held coordinationv1.Lease
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(l), &held); err != nil {
			return err
		}
		prefix := runs.ExecutorPrefix + "test/"
		if name, ok := strings.CutPrefix(ptr.Deref(held.Spec.HolderIdentity, ""), prefix); ok {
			name, _, _ = strings.Cut(name, "#")
			var o v1.Operation
			if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: l.Namespace, Name: name}, &o); err != nil {
				return err
			}
			r := released{materials: o.Status.Materials}
			if o.Spec.Disrupt != nil {
				var m v1.Machine
				if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: l.Namespace, Name: o.Spec.Disrupt.Name}, &m); err != nil {
					return err
				}
				if c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption); c != nil {
					r.disruption = c.Reason
				}
			}
			atRelease.Lock()
			atRelease.m[l.Namespace+"/"+name] = append(atRelease.m[l.Namespace+"/"+name], r)
			atRelease.Unlock()
		}
	}
	return c.Client.Update(ctx, obj, opts...)
}

type statusWatched struct{ client.SubResourceWriter }

// Patch reads the Lease right before the end of an Operation is written.
func (s statusWatched) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	if o, ok := obj.(*v1.Operation); ok && (o.Status.Phase == v1.OperationSucceeded || o.Status.Phase == v1.OperationFailed) {
		var lease coordinationv1.Lease
		err := k8sClient.Get(ctx, client.ObjectKey{Namespace: o.Namespace, Name: enginekube.LeaseName(o.Spec.ClusterRef.Name)}, &lease)
		if err := client.IgnoreNotFound(err); err != nil {
			return err
		}
		leaseAtEnd.LoadOrStore(o.Namespace+"/"+o.Name, ptr.Deref(lease.Spec.HolderIdentity, ""))
	}
	return s.SubResourceWriter.Patch(ctx, obj, patch, opts...)
}

// releasedWith checks that the Operation's status already had these materials when its job first
// released the cluster's Lease. A rotation that takes the Lease next must see what the job issued.
func releasedWith(t *testing.T, ns, name string, materials []v1.MaterialVersion) {
	t.Helper()
	got := releases(ns, name)
	if len(got) == 0 || !equality.Semantic.DeepEqual(got[0].materials, materials) {
		t.Fatalf("the materials of %s at each release: %+v, want %+v first", name, got, materials)
	}
}

// releasedDisruption checks that the Machine's Disruption condition already had this reason
// whenever a job of the Operation name released the cluster's Lease. A disrupt Operation that takes
// the Lease next must approve after the end of this one.
func releasedDisruption(t *testing.T, ns, name, reason string) {
	t.Helper()
	got := releases(ns, name)
	if len(got) == 0 || slices.ContainsFunc(got, func(r released) bool { return r.disruption != reason }) {
		t.Fatalf("%s's releases of the Lease: %+v, want each with the Machine %s", name, got, reason)
	}
}

// releases returns the state of the Operation ns/name at each release of the cluster's Lease.
func releases(ns, name string) []released {
	atRelease.Lock()
	defer atRelease.Unlock()
	return slices.Clone(atRelease.m[ns+"/"+name])
}

// freedBeforeEnd checks that nobody held the cluster's Lease any more when the Operation name was
// written as ended. chalkctl --here and cluster export rely on this.
func freedBeforeEnd(t *testing.T, ns, name string) {
	t.Helper()
	holder, ok := leaseAtEnd.Load(ns + "/" + name)
	if !ok || holder != "" {
		t.Fatalf("the Lease when %s ended: held by %q (recorded %t)", name, holder, ok)
	}
}

// holdLease takes the cluster's Lease as chalkctl/alice for an hour. The returned function releases
// it.
func holdLease(t *testing.T, ns, cluster string) func() {
	t.Helper()
	now := metav1.NewMicroTime(time.Now())
	create(t, ns, &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: enginekube.LeaseName(cluster)}, Spec: coordinationv1.LeaseSpec{
		HolderIdentity: ptr.To("chalkctl/alice@x1#1-abcdefgh"), LeaseDurationSeconds: ptr.To[int32](3600), AcquireTime: &now, RenewTime: &now}})
	return func() {
		update(t, ns, enginekube.LeaseName(cluster), &coordinationv1.Lease{}, func(l *coordinationv1.Lease) { l.Spec.HolderIdentity = nil })
	}
}

// A rotation of the node issuer runs from beginning to end and takes a token in the cluster's run
// record.
func TestRotateTheNodeIssuerThroughAnOperation(t *testing.T) {
	ns := namespace(t)
	restingCluster(t, ns)
	before := storeOf(t, ns).NodeIssuer.Current.Certificate
	create(t, ns, op(ns, "c-node-issuer", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "node-issuer"}}))
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationSucceeded, ops.ReasonSucceeded))
	if s := storeOf(t, ns); s.Rotation != nil || s.NodeIssuer.Current.Certificate == before {
		t.Fatal("the node issuer did not rotate")
	}
	var o v1.Operation
	if err := get(t, ns, "c-node-issuer", &o); err != nil || o.Status.Fence == "" || o.Status.Rotation == nil || o.Status.Finished == nil {
		t.Fatalf("status %+v, %v", o.Status, err)
	}
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil || cl.Status.Run == nil || cl.Status.Run.Fence == "" {
		t.Fatalf("no token in the run record: %v, %+v", err, cl.Status.Run)
	}
	eventually(t, func() error { return event(t, ns, "c-node-issuer", "OperationStarted") })
	eventually(t, func() error { return event(t, ns, "c-node-issuer", "OperationSucceeded") })
}

// A rotation of the cluster CA pauses before its finish at the clientCertificates guard. It
// finishes once finishNow is set.
func TestTheCAWaitsAtItsGuardUntilFinishNow(t *testing.T) {
	ns := namespace(t)
	restingCluster(t, ns)
	create(t, ns, op(ns, "c-ca", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "ca"}}))
	eventually(t, phaseOf(t, ns, "c-ca", v1.OperationPaused, ops.ReasonGuard))
	var o v1.Operation
	if err := get(t, ns, "c-ca", &o); err != nil {
		t.Fatal(err)
	}
	if g := o.Status.Rotation.Guards; len(g) != 1 || g[0].Name != "clientCertificates" || g[0].Until == nil || o.Status.Rotation.Asked == nil {
		t.Fatalf("rotation %+v", o.Status.Rotation)
	}
	eventually(t, func() error { return event(t, ns, "c-ca", "GuardWaiting") })
	update(t, ns, "c-ca", &v1.Operation{}, func(o *v1.Operation) { o.Spec.Rotate.FinishNow = true })
	eventually(t, phaseOf(t, ns, "c-ca", v1.OperationSucceeded, ops.ReasonSucceeded))
	if s := storeOf(t, ns); s.Rotation != nil {
		t.Fatalf("the store still records rotation %+v", s.Rotation)
	}
	eventually(t, func() error { return event(t, ns, "c-ca", "GuardPassed") })
}

// A revoke records its cutoff in the Operation, and the Cluster's trust shows it.
func TestRevokeThroughAnOperation(t *testing.T) {
	ns := namespace(t)
	restingCluster(t, ns)
	create(t, ns, op(ns, "revoke-n9", v1.OperationSpec{ClusterRef: onC, Revoke: &v1.RevokeOperation{Name: "n9", Reason: "test"}}))
	eventually(t, phaseOf(t, ns, "revoke-n9", v1.OperationSucceeded, ops.ReasonSucceeded))
	freedBeforeEnd(t, ns, "revoke-n9")
	var o v1.Operation
	if err := get(t, ns, "revoke-n9", &o); err != nil {
		t.Fatal(err)
	}
	if r := o.Status.Revocation; r == nil || r.IssuedBefore == nil || r.TrustTo <= r.TrustFrom {
		t.Fatalf("revocation %+v", r)
	}
	if cutoff, ok := storeOf(t, ns).CutoffOf("n9"); !ok || !cutoff.Equal(o.Status.Revocation.IssuedBefore.Time) {
		t.Fatalf("store cutoff %v (%t), recorded %v", cutoff, ok, o.Status.Revocation.IssuedBefore)
	}
	eventually(t, func() error {
		var cl v1.Cluster
		if err := get(t, ns, "c", &cl); err != nil {
			return err
		}
		if tr := cl.Status.Trust; tr == nil || len(tr.Revoked) != 1 || tr.Revoked[0].Name != "n9" {
			return fmt.Errorf("trust %+v", tr)
		}
		return nil
	})
}

// An Operation waits while its cluster is paused. Once unpaused, it runs before the run that the
// drifting node needs.
func TestAnOperationWaitsWhileTheClusterIsPaused(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	before := storeOf(t, ns).NodeIssuer.Current.Certificate
	create(t, ns, op(ns, "c-node-issuer", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "node-issuer"}}))
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationPending, ops.ReasonClusterPaused))
	if s := storeOf(t, ns); s.Rotation != nil || s.NodeIssuer.Current.Certificate != before {
		t.Fatal("the rotation began on a paused cluster")
	}
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationSucceeded, ops.ReasonSucceeded))
	if s := storeOf(t, ns); s.NodeIssuer.Current.Certificate == before {
		t.Fatal("the node issuer did not rotate")
	}
}

// An Operation waits while chalkctl holds the Lease, and while the cluster is paused. The cluster's
// run must wait for the Operation, even if a node has drifted.
func TestAQueuedOperationHoldsTheRunBack(t *testing.T) {
	ns := namespace(t)
	release := holdLease(t, ns, "c")
	driftingCluster(t, ns, true)
	create(t, ns, op(ns, "revoke-n9", v1.OperationSpec{ClusterRef: onC, Revoke: &v1.RevokeOperation{Name: "n9"}}))
	eventually(t, phaseOf(t, ns, "revoke-n9", v1.OperationPending, ops.ReasonClusterPaused))
	update(t, ns, "c", &v1.Cluster{}, func(cl *v1.Cluster) { cl.Spec.Paused = false })
	eventually(t, phaseOf(t, ns, "revoke-n9", v1.OperationPending, ops.ReasonLeaseHeld))
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonOperationQueued, "revoke-n9"))
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil || cl.Status.Run != nil {
		t.Fatalf("a run started before the Operation: %+v, %v", cl.Status.Run, err)
	}
	release()
	eventually(t, phaseOf(t, ns, "revoke-n9", v1.OperationSucceeded, ops.ReasonSucceeded))
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		if run.Kind != "deliver" || run.State != "Succeeded" {
			return fmt.Errorf("run %s %s", run.Kind, run.State)
		}
		return nil
	}))
}

// If the controller crashes right after it saved the beginning of a rotation, the Operation
// continues that rotation. It does not begin another one, and the rotation keeps its begin time.
func TestAnOperationGoesOnWithTheRecordedRotation(t *testing.T) {
	ns := namespace(t)
	release := holdLease(t, ns, "c")
	restingCluster(t, ns)
	create(t, ns, op(ns, "c-node-issuer", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "node-issuer"}}))
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationPending, ops.ReasonLeaseHeld))
	// The state after such a crash: the store records the rotation, but the Operation's status does
	// not.
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil {
		t.Fatal(err)
	}
	st, err := secretsourcekube.LoadStore(t.Context(), k8sClient, &cl)
	if err != nil {
		t.Fatal(err)
	}
	next, err := st.Secrets.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if err := next.BeginRotation(clustersecrets.Target{Cluster: "c", Name: clustersecrets.TargetNodeIssuer}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(t.Context(), k8sClient, next); err != nil {
		t.Fatal(err)
	}
	begun := storeOf(t, ns).Rotation.Begun
	release()
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationSucceeded, ops.ReasonSucceeded))
	var got v1.Operation
	if err := get(t, ns, "c-node-issuer", &got); err != nil || got.Status.Rotation == nil || got.Status.Rotation.Begun == nil ||
		!got.Status.Rotation.Begun.Time.Equal(begun.Truncate(time.Second)) {
		t.Fatalf("rotation %+v, want begun %v (%v)", got.Status.Rotation, begun, err)
	}
}

// Operations created by the controller are deleted when their history time has passed. Those
// created by an operator stay.
func TestTheControllersOperationsExpire(t *testing.T) {
	ns := namespace(t)
	finished := metav1.NewTime(time.Now().Add(-time.Hour))
	for _, name := range []string{"w3-remove", "kept"} {
		o := op(ns, name, v1.OperationSpec{ClusterRef: onC, Remove: &v1.NameOperation{Name: "w3"}})
		if name == "w3-remove" {
			o.Labels = map[string]string{ops.LabelCreatedBy: ops.CreatedBy}
		}
		create(t, ns, o)
		if err := setStatus(t, ns, name, func(o *v1.Operation) { o.Status.Phase, o.Status.Finished = v1.OperationSucceeded, &finished }); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, func() error {
		if err := get(t, ns, "w3-remove", &v1.Operation{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Operation stays: %v", err)
		}
		return nil
	})
	if err := get(t, ns, "kept", &v1.Operation{}); err != nil {
		t.Fatalf("the operator's Operation: %v", err)
	}
}

// flavoredCluster creates the cluster c in ns with one installed node n1 that needs no run. It uses
// the image of the flavor fixture, and its store contains fixtureCA.
func flavoredCluster(t *testing.T, ns string) {
	t.Helper()
	secrets, err := clustersecrets.Generate("c", "fixture", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.Sync(nodetest.FixtureDeclarations(), time.Now()); err != nil {
		t.Fatal(err)
	}
	tag, _ := nodetest.FlavoredImage(t, nodetest.RootHash)
	n := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, false)
	atRest(t, ns)
}

// staleOf checks the Stale condition of the Operation name.
func staleOf(t *testing.T, ns, name string, status metav1.ConditionStatus, reason string) func() error {
	return func() error {
		var o v1.Operation
		if err := get(t, ns, name, &o); err != nil {
			return err
		}
		if c := meta.FindStatusCondition(o.Status.Conditions, v1.ConditionStale); c == nil || c.Status != status || c.Reason != reason {
			return fmt.Errorf("Stale %+v; phase %s, Progressing %+v", c, o.Status.Phase, meta.FindStatusCondition(o.Status.Conditions, v1.ConditionProgressing))
		}
		return nil
	}
}

// issuedBy reports whether the certificate under key in the Secret name was issued by the PEM
// certificate ca.
func issuedBy(t *testing.T, ns, name, key, ca string) bool {
	t.Helper()
	var sec corev1.Secret
	if err := get(t, ns, name, &sec); err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.ParseCertificate(sec.Data[key])
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := pki.ParseCertificate([]byte(ca))
	if err != nil {
		t.Fatal(err)
	}
	return leaf.CheckSignatureFrom(issuer) == nil
}

// An Operation whose outputs derive from a material records the material's versions and is Current.
// When that material is rotated:
//
//  1. The outputs become stale once the accept phase is applied, and the controller runs the
//     Operation again.
//  2. The rotation only finishes after that.
//  3. The finish makes the outputs stale again, and the controller refreshes them once more.
//
// At the end, the Secret has a certificate of the new CA.
func TestStaleOutputsAreRefreshedAroundARotation(t *testing.T) {
	ns := namespace(t)
	flavoredCluster(t, ns)
	create(t, ns, op(ns, "cred", v1.OperationSpec{ClusterRef: onC, Run: &v1.RunOperation{Operation: "fixture/credential",
		Outputs: map[string]v1.OperationOutput{"credential": {Secret: &v1.LocalRef{Name: "cred"}}}}}))
	eventually(t, phaseOf(t, ns, "cred", v1.OperationSucceeded, ops.ReasonSucceeded))
	eventually(t, staleOf(t, ns, "cred", metav1.ConditionFalse, ops.ReasonCurrent))
	var first v1.Operation
	if err := get(t, ns, "cred", &first); err != nil || len(first.Status.Materials) != 1 || first.Status.Expires == nil {
		t.Fatalf("status %+v, %v", first.Status, err)
	}
	if s := storeOf(t, ns); !issuedBy(t, ns, "cred", "credential", s.Materials["fixtureCA"].Current.Certificate) {
		t.Fatal("the Secret does not hold a certificate of fixtureCA")
	}
	freedBeforeEnd(t, ns, "cred")
	releasedWith(t, ns, "cred", first.Status.Materials)
	create(t, ns, op(ns, "c-fixture", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "fixtureCA"}}))
	eventually(t, phaseOf(t, ns, "c-fixture", v1.OperationSucceeded, ops.ReasonSucceeded))
	eventually(t, func() error {
		var o v1.Operation
		if err := get(t, ns, "cred", &o); err != nil {
			return err
		}
		if o.Status.Refreshed == nil || len(o.Status.Materials) != 1 || o.Status.Materials[0].Issuer == first.Status.Materials[0].Issuer {
			return fmt.Errorf("materials %+v, refreshed %v", o.Status.Materials, o.Status.Refreshed)
		}
		return staleOf(t, ns, "cred", metav1.ConditionFalse, ops.ReasonCurrent)()
	})
	if s := storeOf(t, ns); !issuedBy(t, ns, "cred", "credential", s.Materials["fixtureCA"].Current.Certificate) {
		t.Fatal("the Secret does not hold a certificate of the new fixtureCA")
	}
	for _, reason := range []string{"OutputsStale", "OutputsRefreshed"} {
		eventually(t, func() error { return event(t, ns, "cred", reason) })
	}
	for _, reason := range []string{"GuardWaiting", "GuardPassed"} {
		eventually(t, func() error { return event(t, ns, "c-fixture", reason) })
	}
}

// TestOperationStatusWritesBindTheUID: a job writes its status only to the Operation it started
// with, not to a later one of the same name.
func TestOperationStatusWritesBindTheUID(t *testing.T) {
	ns := namespace(t)
	spec := v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "nowhere"}, Revoke: &v1.RevokeOperation{Name: "w9"}}
	create(t, ns, op(ns, "rev", spec))
	eventually(t, phaseOf(t, ns, "rev", v1.OperationPending, ops.ReasonClusterUnknown))
	var earlier v1.Operation
	if err := get(t, ns, "rev", &earlier); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(t.Context(), &earlier); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "rev", &v1.Operation{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("rev stays: %v", err)
		}
		return nil
	})
	create(t, ns, op(ns, "rev", spec))
	eventually(t, phaseOf(t, ns, "rev", v1.OperationPending, ops.ReasonClusterUnknown))
	err := controllers.SetOperationStatus(t.Context(), k8sClient, &earlier, func(o *v1.Operation) {
		o.Status.Phase, o.Status.Last = v1.OperationSucceeded, "the earlier job's"
	})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("the earlier job's write: %v", err)
	}
	var later v1.Operation
	if err := get(t, ns, "rev", &later); err != nil || later.Status.Phase != v1.OperationPending || later.Status.Last != "" {
		t.Fatalf("the later Operation: phase %s, last %q: %v", later.Status.Phase, later.Status.Last, err)
	}
}
