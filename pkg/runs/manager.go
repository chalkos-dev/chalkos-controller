package runs

import (
	"context"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
)

// Manager runs at most one job per cluster, each in its own goroutine, because the engine blocks
// until a run ends. Reconciles only start and stop jobs. J is the type of the job: a Job or an
// Operation's.
//
// It is a controller-runtime Runnable for the leader. When the controller loses leadership, the
// manager cancels all jobs and waits until their runs have recorded where they stopped.
type Manager[J any] struct {
	// Execute runs a job of the cluster key until it ends. ctx has the job's engine.Stopper and is
	// cancelled when the manager stops.
	Execute func(ctx context.Context, key client.ObjectKey, job J) error
	// Ended is optional. It is called with each job that ended and its error. The Cluster
	// reconciler uses it to trigger a reconcile.
	Ended func(key client.ObjectKey, job J, err error)

	mu  sync.Mutex
	ctx context.Context
	// stopped is set when Start begins to wait for the jobs. Run then starts no more jobs, because
	// the wait could end before such a job started.
	stopped bool
	jobs    map[client.ObjectKey]*running[J]
	last    map[client.ObjectKey]ended
	wg      sync.WaitGroup
}

type running[J any] struct {
	job     J
	stopper *engine.Stopper
}

type ended struct {
	at  time.Time
	err error
}

var _ manager.LeaderElectionRunnable = (*Manager[Job])(nil)

// NeedLeaderElection makes the manager run only on the leader.
func (*Manager[J]) NeedLeaderElection() bool { return true }

// Start allows jobs to run until ctx ends, and then waits until they have ended.
func (m *Manager[J]) Start(ctx context.Context) error {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	<-ctx.Done()
	m.mu.Lock()
	m.stopped = true
	m.mu.Unlock()
	m.wg.Wait()
	return nil
}

// Run starts job for the cluster key and reports whether it did. It does not start a job while
// another one runs for the cluster, before Start, or after the manager has stopped.
func (m *Manager[J]) Run(key client.ObjectKey, job J) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil || m.stopped || m.ctx.Err() != nil {
		return false
	}
	if _, ok := m.jobs[key]; ok {
		return false
	}
	if m.jobs == nil {
		m.jobs, m.last = map[client.ObjectKey]*running[J]{}, map[client.ObjectKey]ended{}
	}
	s := engine.NewStopper()
	m.jobs[key] = &running[J]{job: job, stopper: s}
	delete(m.last, key)
	ctx := engine.WithStopper(m.ctx, s)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		err := m.Execute(ctx, key, job)
		m.mu.Lock()
		delete(m.jobs, key)
		m.last[key] = ended{at: time.Now(), err: err}
		m.mu.Unlock()
		if m.Ended != nil {
			m.Ended(key, job, err)
		}
	}()
	return true
}

// Stop asks the cluster's job to stop at its next safe point, and reports whether a run received
// the request. A job that has not reached its run yet stops after the run's first wave.
func (m *Manager[J]) Stop(key client.ObjectKey) bool {
	m.mu.Lock()
	r, ok := m.jobs[key]
	m.mu.Unlock()
	return ok && r.stopper.Stop()
}

// Active returns the job that runs for the cluster key, if any.
func (m *Manager[J]) Active(key client.ObjectKey) (J, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.jobs[key]
	if !ok {
		var none J
		return none, false
	}
	return r.job, true
}

// Last returns when the cluster's last job ended, and its error. Both are zero if no job has ended
// yet or while one runs.
func (m *Manager[J]) Last(key client.ObjectKey) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.last[key]
	return e.at, e.err
}
