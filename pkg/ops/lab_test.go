package ops_test

import (
	"context"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver/delivertest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation/rotationtest"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// lab is an Env for the nodes n1 and n2 of the cluster lab. Its store is in memory.
type lab struct {
	env   *ops.Env
	nodes *rotationtest.Cluster
	store *rotationtest.Store
	// writes counts the writes to the store through env.Update.
	writes int
}

// nodes adapts rotationtest's nodes to flavor.Nodes. They are reached with the current secrets in
// the store.
type nodes struct {
	l *lab
	c flavor.Cluster
}

func (n nodes) Cluster() flavor.Cluster { return n.c }
func (n nodes) Call(ctx context.Context, node string, fn func(*client.Conn) error) error {
	return n.l.nodes.Call(ctx, n.l.store.Secrets(), rotation.Node{Name: node}, fn)
}
func (n nodes) ViaFirst(ctx context.Context, names []string, next func(error) bool, fn func(*client.Conn) error) (string, error) {
	return flavor.ViaFirst(ctx, n.Call, names, next, fn)
}

func newLab(t *testing.T) *lab {
	t.Helper()
	s := secretstest.Cluster(t, "lab", time.Now())
	l := &lab{}
	l.nodes = rotationtest.NewInProcess(t, s, []rotationtest.Spec{{Name: "n1"}, {Name: "n2"}})
	l.store = rotationtest.NewStore(t, s)
	dc := delivertest.Cluster(t, "n1", "n2")
	l.env = &ops.Env{Cluster: dc, Nodes: nodes{l, dc}, Call: l.nodes.Call, Store: &engine.MemoryStore{},
		Secrets: &s, SecretsName: "lab-secrets", Rotations: l.store, Executor: "controller/test/op",
		Poll: time.Second, Timeout: time.Minute}
	// Update writes to the rotation store, so the Steps of a rotation and the job's other writes
	// use the same store.
	l.env.Update = func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
		s, version, err := l.store.Load(ctx)
		if err != nil {
			return clustersecrets.Secrets{}, err
		}
		changed, err := change(&s)
		if err != nil || !changed {
			return s, err
		}
		l.writes++
		return s, l.store.Save(ctx, s, version, rotation.TransitionNone)
	}
	return l
}

// execute runs the job with the current content of the store. The controller also reads the store
// for each job.
func (l *lab) execute(ctx context.Context, job ops.Job) (ops.Outcome, error) {
	s := l.store.Secrets()
	l.env.Secrets = &s
	return ops.Execute(ctx, l.env, job)
}
