package ops_test

import (
	"errors"
	"strings"
	"testing"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

func rotateJob(target string, finishNow, begin bool) ops.Job {
	return ops.Job{Name: "op", UID: "uid-op", Begin: begin,
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "lab"}, Rotate: &v1.RotateOperation{Target: target, FinishNow: finishNow}}}
}

// The finish of a node issuer rotation waits for nothing, so one job runs it from begin to end. It
// takes a token of the cluster, and afterwards the store records no rotation.
func TestRotateTheNodeIssuer(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		out, err := l.execute(t.Context(), rotateJob("node-issuer", false, true))
		if err != nil {
			t.Fatal(err)
		}
		if out.Phase != v1.OperationSucceeded || out.Rotation == nil || out.Rotation.Begun == nil || out.Rotation.Finished == "" {
			t.Fatalf("outcome %+v, rotation %+v", out, out.Rotation)
		}
		if !strings.HasPrefix(out.Fence, "lab/") {
			t.Fatalf("fence %q", out.Fence)
		}
		if l.store.Secrets().Rotation != nil {
			t.Fatal("the store still records the rotation")
		}
		ts := l.store.Transitions()
		if ts[0] != rotation.TransitionBegin || ts[len(ts)-1] != rotation.TransitionEnd {
			t.Fatalf("transitions %v", ts)
		}
	})
}

// A rotation of the cluster CA runs to its refresh phase and pauses at its clientCertificates
// guard. The status shows the guard and when it was asked. A later job with finishNow continues the
// recorded rotation, does not begin another, and finishes it.
func TestRotateTheCAWaitsAtItsGuard(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		job := rotateJob("ca", false, true)
		out, err := l.execute(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		g := out.Rotation.Guards
		if out.Phase != v1.OperationPaused || out.Reason != ops.ReasonGuard || out.Rotation.Phase != "refresh" || out.Rotation.Asked == nil ||
			len(g) != 1 || g[0].Kind != v1.GuardTime || g[0].Name != "clientCertificates" || g[0].Until == nil || !g[0].Overridable {
			t.Fatalf("first job: %+v, rotation %+v", out, out.Rotation)
		}
		if !strings.Contains(out.Message, "set spec.rotate.finishNow to finish now") {
			t.Fatalf("message %q", out.Message)
		}
		job.Begin, job.Spec.Rotate.FinishNow, job.Status.Rotation = false, true, out.Rotation
		if out, err = l.execute(t.Context(), job); err != nil || out.Phase != v1.OperationSucceeded {
			t.Fatalf("second job: %+v, %v", out, err)
		}
		begins := 0
		for _, tr := range l.store.Transitions() {
			if tr == rotation.TransitionBegin {
				begins++
			}
		}
		if begins != 1 {
			t.Fatalf("%d begins", begins)
		}
	})
}

// If finishNow is set from the start, one job runs the whole rotation of the cluster CA.
func TestRotateFinishNowFromTheBegin(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		if out, err := l.execute(t.Context(), rotateJob("ca", true, true)); err != nil || out.Phase != v1.OperationSucceeded {
			t.Fatalf("%+v, %v", out, err)
		}
	})
}

// A target that the cluster's images do not declare is refused before anything is recorded.
func TestRotateRefusesAnUnknownTarget(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		_, err := l.execute(t.Context(), rotateJob("no-such-material", false, true))
		if _, ok := errors.AsType[*ops.Refused](err); !ok {
			t.Fatalf("err %v, want a refusal", err)
		}
		if len(l.store.Transitions()) != 0 {
			t.Fatal("something was saved")
		}
	})
}

// If a node does not answer, a rotation that has begun stops after the timeout. The error is
// retried and is not a refusal. The rotation stays recorded, and a later job finishes it.
func TestRotateStopsAtADeadNodeAndResumes(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		// n2 stops answering only after the rotation has begun, so the checks at the start pass.
		l.env.Progress = func(o ops.Outcome) error {
			if o.Rotation != nil && o.Rotation.Begun != nil {
				l.nodes.Mu.Lock()
				l.nodes.Failing = func(node string) bool { return node == "n2" }
				l.nodes.Mu.Unlock()
			}
			return nil
		}
		out, err := l.execute(t.Context(), rotateJob("node-issuer", false, true))
		if _, refused := errors.AsType[*ops.Refused](err); err == nil || refused || !strings.Contains(err.Error(), "n2") {
			t.Fatalf("err %v", err)
		}
		if out.Rotation == nil || out.Rotation.Begun == nil || l.store.Secrets().Rotation == nil {
			t.Fatal("the rotation is not recorded")
		}
		l.env.Progress = nil
		l.nodes.Mu.Lock()
		l.nodes.Failing = nil
		l.nodes.Mu.Unlock()
		job := rotateJob("node-issuer", false, false)
		job.Status.Rotation = out.Rotation
		if out, err = l.execute(t.Context(), job); err != nil || out.Phase != v1.OperationSucceeded {
			t.Fatalf("resume: %+v, %v", out, err)
		}
	})
}

// The job stops if Progress fails, for example because the Operation is gone.
func TestRotateStopsWhenTheOperationIsGone(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		gone := errors.New("the Operation is gone")
		l.env.Progress = func(ops.Outcome) error { return gone }
		if _, err := l.execute(t.Context(), rotateJob("node-issuer", false, true)); !errors.Is(err, gone) {
			t.Fatalf("err %v", err)
		}
	})
}
