package runs

import (
	"context"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
)

// Manager runs at most one job per cluster, each in a goroutine of its own: the engine runs a run
// to its end, so a reconcile only starts and stops jobs. It is a controller-runtime Runnable that
// runs on the leader alone; when the controller stops leading, it cancels every job, whose run
// records where it stopped, and waits for them. J is the job's type: a Job, or an Operation's.
type Manager[J any] struct {
	// Execute runs a job of the cluster key to its end. ctx carries the job's engine.Stopper and
	// ends when the manager stops.
	Execute func(ctx context.Context, key client.ObjectKey, job J) error
	// Ended, when set, hears each job that ended and its error, as the Cluster reconciler's
	// channel does.
	Ended func(key client.ObjectKey, job J, err error)

	mu  sync.Mutex
	ctx context.Context
	// stopped is set once Start waits for the jobs, after which Run starts none: a job it added
	// then could start after the wait ended.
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

// NeedLeaderElection runs the manager on the leader alone.
func (*Manager[J]) NeedLeaderElection() bool { return true }

// Start lets jobs run until ctx ends, then waits for them to end.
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

// Run starts job on the cluster key and reports whether it did: not while a job runs there, nor
// before Start or after the manager stopped.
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

// Stop asks the job on the cluster key to stop at its next safe point, and reports whether a run
// listened. A job that has not reached its run yet stops after its first wave.
func (m *Manager[J]) Stop(key client.ObjectKey) bool {
	m.mu.Lock()
	r, ok := m.jobs[key]
	m.mu.Unlock()
	return ok && r.stopper.Stop()
}

// Active is the job that runs on the cluster key.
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

// Last is when the cluster's last job ended and the error it ended with; zero values before one
// ended, and while one runs.
func (m *Manager[J]) Last(key client.ObjectKey) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.last[key]
	return e.at, e.err
}
