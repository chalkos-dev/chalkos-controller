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

// onC names the cluster c, which installCluster creates.
var onC = v1.LocalRef{Name: "c"}

// restingCluster creates in ns the cluster c of one installed node n1 that runs the config and the
// image its objects give it: no run starts, so only the Operation acts.
func restingCluster(t *testing.T, ns string) {
	t.Helper()
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, false)
	atRest(t, ns)
}

// restingDocs are the documents installCluster gives its node, whose image is tag.
func restingDocs(tag string) string {
	return nodetest.SystemDisk + "---\n" + nodetest.Network + "---\n" + nodetest.InsecureRegistry(tag)
}

// atRest waits until the cluster c is up to date without having run: a run would race the
// Operation of the test for the Lease.
func atRest(t *testing.T, ns string) {
	t.Helper()
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonUpToDate, ""))
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil || cl.Status.Run != nil {
		t.Fatalf("the cluster ran: %+v, %v", cl.Status.Run, err)
	}
}

// phaseOf checks the Operation name's phase and the reason of its Progressing condition.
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

// leaseAtEnd holds, for each Operation ns/name, who held its cluster's Lease when the OpRunner
// first wrote it Succeeded or Failed: "" for no one.
var leaseAtEnd sync.Map

// released is what an Operation and its Machine showed when its job released the cluster's
// Lease: the Operation's material versions and, for a disrupt Operation, the reason of the
// Machine's Disruption condition.
type released struct {
	materials  []v1.MaterialVersion
	disruption string
}

// atRelease holds, for each Operation ns/name, what it showed each time its job released the
// cluster's Lease.
var atRelease = struct {
	sync.Mutex
	m map[string][]released
}{m: map[string][]released{}}

// endsWatched is the OpRunner's client: its status writes fill leaseAtEnd, and its releases of
// a Lease atRelease.
type endsWatched struct{ client.Client }

func (c endsWatched) Status() client.SubResourceWriter {
	return statusWatched{SubResourceWriter: c.Client.Status()}
}

// Update reads, before an Operation's job releases the cluster's Lease, what the Operation and
// its Machine show.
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

// Patch reads the Lease before the end it writes becomes visible.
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

// releasedWith checks that the Operation name's job first released the cluster's Lease with its
// status showing materials: a rotation that takes the Lease next finds what the job issued.
func releasedWith(t *testing.T, ns, name string, materials []v1.MaterialVersion) {
	t.Helper()
	got := releases(ns, name)
	if len(got) == 0 || !equality.Semantic.DeepEqual(got[0].materials, materials) {
		t.Fatalf("the materials of %s at each release: %+v, want %+v first", name, got, materials)
	}
}

// releasedDisruption checks that the Machine of the disrupt Operation name showed the reason of
// its Disruption condition each time a job of it released the cluster's Lease: a disrupt Operation that
// takes the Lease next approves after this one ended.
func releasedDisruption(t *testing.T, ns, name, reason string) {
	t.Helper()
	got := releases(ns, name)
	if len(got) == 0 || slices.ContainsFunc(got, func(r released) bool { return r.disruption != reason }) {
		t.Fatalf("%s's releases of the Lease: %+v, want each with the Machine %s", name, got, reason)
	}
}

// releases is what the Operation ns/name showed at each release of the cluster's Lease.
func releases(ns, name string) []released {
	atRelease.Lock()
	defer atRelease.Unlock()
	return slices.Clone(atRelease.m[ns+"/"+name])
}

// freedBeforeEnd checks that no one held the cluster's Lease when the Operation name ended: one
// that ended is done with the Lease, as chalkctl --here and cluster export expect.
func freedBeforeEnd(t *testing.T, ns, name string) {
	t.Helper()
	holder, ok := leaseAtEnd.Load(ns + "/" + name)
	if !ok || holder != "" {
		t.Fatalf("the Lease when %s ended: held by %q (recorded %t)", name, holder, ok)
	}
}

// holdLease has chalkctl/alice hold the cluster's Lease for an hour; the returned func frees it.
func holdLease(t *testing.T, ns, cluster string) func() {
	t.Helper()
	now := metav1.NewMicroTime(time.Now())
	create(t, ns, &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: enginekube.LeaseName(cluster)}, Spec: coordinationv1.LeaseSpec{
		HolderIdentity: ptr.To("chalkctl/alice@x1#1-abcdefgh"), LeaseDurationSeconds: ptr.To[int32](3600), AcquireTime: &now, RenewTime: &now}})
	return func() {
		update(t, ns, enginekube.LeaseName(cluster), &coordinationv1.Lease{}, func(l *coordinationv1.Lease) { l.Spec.HolderIdentity = nil })
	}
}

// A node issuer rotation runs from its begin to its end and takes a token in
// the cluster's run record.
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

// The cluster CA's rotation runs to its finish and pauses at its clientCertificates guard, and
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

// A revoke writes the cutoff it recorded in the Operation, and the Cluster's trust shows it.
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

// An Operation waits while its cluster is paused and runs once it is unpaused, before the run the
// drifting node wants.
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

// An Operation whose Lease chalkctl holds waits, and the cluster's run waits for it: a drifting
// cluster starts no run before the Operation ran. While the cluster is paused, the Operation
// waits for it.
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

// After a crash right after the begin's save, the Operation goes on with the rotation the store
// records: it begins none, and the rotation keeps its begin time.
func TestAnOperationGoesOnWithTheRecordedRotation(t *testing.T) {
	ns := namespace(t)
	release := holdLease(t, ns, "c")
	restingCluster(t, ns)
	create(t, ns, op(ns, "c-node-issuer", v1.OperationSpec{ClusterRef: onC, Rotate: &v1.RotateOperation{Target: "node-issuer"}}))
	eventually(t, phaseOf(t, ns, "c-node-issuer", v1.OperationPending, ops.ReasonLeaseHeld))
	// What a controller that crashed after the begin's save leaves: the rotation in the store, and
	// none in the Operation's status.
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

// A controller-made Operation goes once the history passed since it finished; one an operator
// made stays.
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

// flavoredCluster creates in ns the cluster c of one installed node n1 at rest, on the image of
// the flavor fixture, whose store holds fixtureCA.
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

// staleOf checks the Operation name's Stale condition.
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

// issuedBy reports whether the certificate under key of the Secret name was issued by the CA of
// the PEM certificate ca.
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

// A flavor operation whose outputs derive from a material records its versions and is Current. A
// rotation of the material makes it stale once its accept phase is applied; the controller runs it
// again, the rotation's finish waits for that and then finishes, and the finish makes the outputs
// stale once more, which the controller refreshes too. The Secret ends up holding a certificate
// of the new CA.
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

// TestOperationStatusWritesBindTheUID writes a job's status to the Operation it started with
// alone: one of the same name that replaced it counts as gone, and keeps its status.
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
