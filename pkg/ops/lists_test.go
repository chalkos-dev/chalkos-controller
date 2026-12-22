package ops_test

import (
	"errors"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

func listJob(spec v1.OperationSpec) ops.Job {
	spec.ClusterRef = v1.LocalRef{Name: "lab"}
	return ops.Job{Name: "op", UID: "uid-op", Spec: spec}
}

// A revoke records its cutoff in the Operation before it writes the store, and writes the store
// once. It takes a token and pushes the new trust to every node. A resumed job uses the recorded
// cutoff, so it changes nothing.
func TestRevokeRecordsFirstAndWritesOnce(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		from := l.store.Secrets().TrustGeneration
		recordedAfter := -1
		l.env.Progress = func(o ops.Outcome) error {
			if o.Revocation != nil && o.Revocation.IssuedBefore != nil && recordedAfter < 0 {
				recordedAfter = l.writes
			}
			return nil
		}
		job := listJob(v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "n2", Reason: "disk replaced"}})
		out, err := l.execute(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		r := out.Revocation
		if out.Phase != v1.OperationSucceeded || r == nil || r.IssuedBefore == nil || r.TrustFrom != int64(from) || r.TrustTo != int64(from)+1 || r.Pushed != 2 {
			t.Fatalf("outcome %+v, revocation %+v", out, r)
		}
		if recordedAfter != 0 {
			t.Fatalf("the cutoff was recorded after %d writes of the store", recordedAfter)
		}
		cutoff, _ := l.store.Secrets().CutoffOf("n2")
		if !cutoff.Equal(r.IssuedBefore.Time) {
			t.Fatalf("store cutoff %v, recorded %v", cutoff, r.IssuedBefore)
		}
		writes := l.writes
		time.Sleep(time.Minute)
		job.Status.Revocation = r
		if _, err := l.execute(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		if again, _ := l.store.Secrets().CutoffOf("n2"); l.writes != writes || !again.Equal(cutoff) {
			t.Fatalf("the resume wrote again: %d writes, cutoff %v → %v", l.writes-writes, cutoff, again)
		}
	})
}

// An unrevoke of a name that is retired or has no cutoff is refused before anything is written.
func TestUnrevokeIsRefusedBeforeTheWrite(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		if _, err := l.execute(t.Context(), listJob(v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "w7", Retire: true}})); err != nil {
			t.Fatal(err)
		}
		writes := l.writes
		for _, name := range []string{"w7", "w8"} {
			_, err := l.execute(t.Context(), listJob(v1.OperationSpec{Unrevoke: &v1.NameOperation{Name: name}}))
			if _, ok := errors.AsType[*ops.Refused](err); !ok || l.writes != writes {
				t.Fatalf("%s: err %v, %d writes", name, err, l.writes-writes)
			}
		}
	})
}

// An unrevoke of a revoked name removes its cutoff and pushes the new trust.
func TestUnrevoke(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		if _, err := l.execute(t.Context(), listJob(v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "n2"}})); err != nil {
			t.Fatal(err)
		}
		out, err := l.execute(t.Context(), listJob(v1.OperationSpec{Unrevoke: &v1.NameOperation{Name: "n2"}}))
		if err != nil || out.Phase != v1.OperationSucceeded || out.Revocation.Pushed != 2 {
			t.Fatalf("%+v, %v", out, err)
		}
		if _, ok := l.store.Secrets().CutoffOf("n2"); ok {
			t.Fatal("n2 still has a cutoff")
		}
	})
}

// A job runs the pending revocations first. The lab has no revoke phase, so they succeed and are
// removed from the store. The prune that follows finds none pending.
func TestPendingRevocationsRunFirst(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		if _, err := l.env.Update(t.Context(), func(s *clustersecrets.Secrets) (bool, error) {
			s.RecordPending([]clustersecrets.PendingRevocation{{Name: "w7", Retired: true}}, time.Now())
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		out, err := l.execute(t.Context(), listJob(v1.OperationSpec{PruneRevoked: &v1.PruneRevokedOperation{}}))
		if err != nil || out.Phase != v1.OperationSucceeded {
			t.Fatalf("%+v, %v", out, err)
		}
		if p := l.store.Secrets().PendingRevocations; len(p) != 0 {
			t.Fatalf("still pending: %v", p)
		}
	})
}

// Removing a node retires its name. The lab's images have no remove phase. A name that is not in
// the cluster is refused, like in chalkctl node remove.
func TestRemoveRetires(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		out, err := l.execute(t.Context(), listJob(v1.OperationSpec{Remove: &v1.NameOperation{Name: "n2"}}))
		if err != nil || out.Phase != v1.OperationSucceeded {
			t.Fatalf("%+v, %v", out, err)
		}
		if !l.store.Secrets().IsRetired("n2") {
			t.Fatal("n2 is not retired")
		}
		_, err = l.execute(t.Context(), listJob(v1.OperationSpec{Remove: &v1.NameOperation{Name: "w9"}}))
		if _, ok := errors.AsType[*ops.Refused](err); !ok || l.store.Secrets().IsRetired("w9") {
			t.Fatalf("w9: %v", err)
		}
	})
}
