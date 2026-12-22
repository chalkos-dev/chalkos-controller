package ops

import (
	"context"
	"errors"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	"github.com/chalkos-dev/chalkos/pkg/sdk/revocation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
)

// ErrUnavailable means that the cluster's store could not be read or written, for example because
// the API server does not answer. Conflicts are not included. Env.Update and Env.Rotations wrap
// such errors with it, and the job is tried again later.
var ErrUnavailable = errors.New("the cluster's secrets store could not be read or written")

// Job is an Operation's job.
type Job struct {
	Name, UID string
	Spec      v1.OperationSpec
	// Status is the Operation's status when the job started. A resumed job reads from it the
	// rotation it runs, the cutoff it recorded or the nodes it has renewed.
	Status v1.OperationStatus
	// Begin begins a new rotation. If false, the job continues the one recorded in the store.
	Begin bool
	// Refresh runs the operation of a succeeded run Operation again, with the same arguments and
	// outputs, because a rotation made the outputs stale.
	Refresh bool
}

// Env is what a job needs to run: its cluster, the cluster's store and callbacks for its progress.
// The controller builds one per job from the cluster's objects. Tests build one from simulated
// nodes.
type Env struct {
	Cluster *deliver.Cluster
	Nodes   flavor.Nodes
	// Dial opens a new connection to an installed node, for a flavor operation.
	Dial func(ctx context.Context, node string) (*client.Conn, error)
	// Call connects to an installed node with the credentials in s, for the rotation driver. A
	// rotation of the cluster CA changes these credentials while it runs.
	Call func(ctx context.Context, s clustersecrets.Secrets, n rotation.Node, fn func(*client.Conn) error) error
	// Store is the cluster's run store, where the job's token is recorded. Lease is the cluster's
	// Lease, which the job holds.
	Store engine.Store
	Lease engine.Lease
	// Secrets is the content of the store when the job read it, and update keeps it current.
	// SecretsName is the store's name.
	Secrets     *clustersecrets.Secrets
	SecretsName string
	// Update reads the store, applies change and writes the result. If change reports false, it
	// writes nothing. After a conflict with another writer it starts again. It returns what it
	// wrote or, without a write, what it read.
	Update func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error)
	// Rotations gives a rotation access to the store.
	Rotations rotation.Store
	// Outputs are the outputs that the cluster's run Operations derive from its materials. The
	// finish of a rotation waits while they are stale. If nil, no outputs are tracked.
	Outputs rotation.Outputs
	// WriteSecret writes data under key into the Secret name, for the outputs of a flavor
	// operation. The Operation owns the Secret.
	WriteSecret func(ctx context.Context, name, key string, data []byte) error
	// Executor is the job's name on the nodes: controller/<pod>/<operation>.
	Executor string
	// Poll is the time between two Steps of a rotation that waits for nodes. Timeout limits each
	// call and each wait for a node, like --timeout of chalkctl rotate.
	Poll, Timeout time.Duration
	// Disruption gives a disrupt Operation access to its Machine. It is nil for other kinds.
	// Overdue is how long a disruption may stay approved before the controller warns.
	Disruption Disruption
	Overdue    time.Duration
	// Progress is called with the job's outcome so far. An error stops the job, for example because
	// the Operation is gone. Some jobs must record something before they act, such as the cutoff of
	// a revoke. They only act after Progress has returned nil.
	Progress func(Outcome) error
	// Say and Warn are called with the job's output lines. They may be nil.
	Say, Warn func(format string, args ...any)
}

// Disruption gives a disrupt Operation access to its Machine. The controller implements it, and
// tests use a fake.
type Disruption interface {
	// Requested returns the reason of the Machine's disrupt request, or "" if there is none.
	Requested(ctx context.Context) (string, error)
	// State returns when the node was handed over and when its request cleared after that, from
	// status.disruption. A zero time means it has not happened yet.
	State(ctx context.Context) (approved, returned time.Time, err error)
	// Approve sets the Machine's Disruption condition to Approved, sets status.disruption.approved
	// and emits the event DisruptionApproved. Returned does the same with Returning,
	// status.disruption.returned and DisruptionReturned. Overdue emits DisruptionOverdue.
	Approve(ctx context.Context, reason string) error
	// Recover handles an attempt that stopped after it showed the approval on the Machine but
	// before it recorded it. If the Machine's Disruption condition is Approved or Returning,
	// Recover sets status.disruption.approved and returns that time. Otherwise it returns zero.
	// Approve writes to the Machine first, so a class never misses an approval that the Operation
	// has recorded.
	Recover(ctx context.Context) (time.Time, error)
	Returned(ctx context.Context) error
	Overdue(ctx context.Context, since time.Duration) error
	// Store returns the run store in status.disruption.record.
	Store() engine.Store
}

// Outcome is the state of the Operation after a job.
type Outcome struct {
	// Phase is Succeeded, or Paused if a rotation waits at its finish guards. It is empty if the
	// job returned an error.
	Phase           v1.OperationPhase
	Reason, Message string
	// Fence is the token the job took, for example prod/43.
	Fence      string
	Last       string
	Rotation   *v1.OperationRotation
	Revocation *v1.OperationRevocation
	Renewed    []string
	Outputs    map[string]v1.OperationOutputStatus
	// Materials and Expires come from the run of a flavor operation: the material versions it read
	// and the expiry of what it issued. They go to status.materials and status.expires.
	Materials []v1.MaterialVersion
	Expires   *metav1.Time
}

// Refused is the error of a job that cannot succeed as requested, for example a rotation of a
// target that the cluster's images do not declare, or an unrevoke of a retired name. It fails the
// Operation. All other errors are retried.
type Refused struct{ Err error }

func (e *Refused) Error() string { return e.Err.Error() }
func (e *Refused) Unwrap() error { return e.Err }

func (env *Env) say(format string, args ...any) {
	if env.Say != nil {
		env.Say(format, args...)
	}
}

func (env *Env) warn(format string, args ...any) {
	if env.Warn != nil {
		env.Warn(format, args...)
	}
}

func (env *Env) progress(out Outcome) error {
	if env.Progress == nil {
		return nil
	}
	return env.Progress(out)
}

// setup returns the cluster's run setup with the secrets of the job.
func (env *Env) setup() *runsetup.Setup {
	return &runsetup.Setup{Nodes: env.Nodes, Cluster: env.Cluster, Secrets: env.Secrets, SecretsName: env.SecretsName,
		Executor: env.Executor, Output: runsetup.Output{Say: env.say, Note: env.say, Warn: env.warn}}
}

// change returns a revocation.Change for the job's cluster. Every job uses it to take its token and
// to run the pending revocations, like chalkctl's commands.
func (env *Env) change() *revocation.Change {
	ch := &revocation.Change{Secrets: env.Secrets, Setup: env.setup(), Store: env.Store, Lease: env.Lease}
	ch.Update = func(ctx context.Context, change func(*clustersecrets.Secrets) error) (clustersecrets.Secrets, error) {
		unchanged := false
		s, err := env.Update(ctx, func(s *clustersecrets.Secrets) (bool, error) {
			err := change(s)
			if unchanged = errors.Is(err, revocation.ErrUnchanged); unchanged {
				return false, nil
			}
			return err == nil, err
		})
		if err == nil && unchanged {
			err = revocation.ErrUnchanged
		}
		return s, err
	}
	return ch
}

// fence takes the job's token on the cluster and runs the pending revocations. It returns the
// change that has the token, a context with the token, and the token as written to status.fence.
func (env *Env) fence(ctx context.Context) (*revocation.Change, context.Context, string, error) {
	ch := env.change()
	if err := ch.Fence(ctx); err != nil {
		return nil, ctx, "", err
	}
	ch.RunPending(ctx)
	f, _ := ch.Token()
	return ch, ch.Context(ctx), f.String(), nil
}
