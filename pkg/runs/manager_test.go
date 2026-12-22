package runs_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

var (
	clusterA = client.ObjectKey{Namespace: "fleet", Name: "a"}
	clusterB = client.ObjectKey{Namespace: "fleet", Name: "b"}
)

// started starts m and waits until it runs. m stops when the test ends.
func started(t *testing.T, m *runs.Manager[runs.Job]) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Start(ctx) }()
	synctest.Wait()
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// A cluster runs one job at a time, while another cluster can run its own. When a job ends, Ended
// is called and the cluster can run the next one.
func TestManagerRunsOneJobPerCluster(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		release := make(chan struct{})
		var mu sync.Mutex
		var ended []client.ObjectKey
		m := &runs.Manager[runs.Job]{
			Execute: func(ctx context.Context, _ client.ObjectKey, _ runs.Job) error {
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			},
			Ended: func(key client.ObjectKey, _ runs.Job, _ error) { mu.Lock(); ended = append(ended, key); mu.Unlock() },
		}
		if m.Run(clusterA, runs.Job{}) {
			t.Fatal("a job started before the manager")
		}
		stop := started(t, m)
		defer stop()
		if !m.Run(clusterA, runs.Job{Target: "t1"}) || m.Run(clusterA, runs.Job{Target: "t2"}) || !m.Run(clusterB, runs.Job{}) {
			t.Fatal("Run")
		}
		if job, ok := m.Active(clusterA); !ok || job.Target != "t1" {
			t.Errorf("Active = %+v, %t", job, ok)
		}
		close(release)
		synctest.Wait()
		mu.Lock()
		n := len(ended)
		mu.Unlock()
		if _, ok := m.Active(clusterA); ok || n != 2 {
			t.Errorf("after the jobs ended: active %t, %d ended", ok, n)
		}
	})
}

// Stop calls the job's Stopper, which a run listens to. When the manager ends, it cancels every job
// and waits for it.
func TestManagerStopsJobs(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		var cancelled bool
		m := &runs.Manager[runs.Job]{Execute: func(ctx context.Context, _ client.ObjectKey, _ runs.Job) error {
			engine.StopperOf(ctx).Listen(t)
			<-ctx.Done()
			cancelled = true
			return ctx.Err()
		}}
		stop := started(t, m)
		if m.Stop(clusterA) {
			t.Error("Stop without a job")
		}
		m.Run(clusterA, runs.Job{})
		synctest.Wait()
		if !m.Stop(clusterA) {
			t.Error("Stop found no run listening")
		}
		stop()
		if !cancelled {
			t.Error("the manager's end did not cancel the job")
		}
		if m.Run(clusterA, runs.Job{}) {
			t.Error("a job started after the manager stopped")
		}
	})
}

// The error of a cluster's last job is kept until the next job starts.
func TestManagerKeepsTheLastError(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		failed := errors.New("the Lease is held")
		block := make(chan struct{})
		calls := 0
		m := &runs.Manager[runs.Job]{Execute: func(ctx context.Context, _ client.ObjectKey, _ runs.Job) error {
			if calls++; calls == 1 {
				return failed
			}
			<-block
			return nil
		}}
		stop := started(t, m)
		defer stop()
		m.Run(clusterA, runs.Job{})
		synctest.Wait()
		if at, err := m.Last(clusterA); !errors.Is(err, failed) || at.IsZero() {
			t.Errorf("Last = %v, %v", at, err)
		}
		m.Run(clusterA, runs.Job{})
		synctest.Wait()
		if at, err := m.Last(clusterA); err != nil || !at.IsZero() {
			t.Errorf("Last while a job runs = %v, %v", at, err)
		}
		close(block)
	})
}

// Ended is called with the job that ended and its error.
func TestEndedHearsTheJob(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		ended := make(chan runs.Job, 1)
		m := &runs.Manager[runs.Job]{
			Execute: func(context.Context, client.ObjectKey, runs.Job) error { return nil },
			Ended:   func(_ client.ObjectKey, job runs.Job, _ error) { ended <- job },
		}
		stop := started(t, m)
		defer stop()
		if !m.Run(clusterA, runs.Job{Target: "t"}) {
			t.Fatal("Run refused")
		}
		if job := <-ended; job.Target != "t" {
			t.Fatalf("ended %+v", job)
		}
	})
}
