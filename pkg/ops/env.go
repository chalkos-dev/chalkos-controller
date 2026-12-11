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

// ErrUnavailable wraps a failure to read or write the cluster's store that is no conflict, as the
// API server not answering: Env.Update and Env.Rotations wrap theirs with it, and the job is tried
// again later.
var ErrUnavailable = errors.New("the cluster's secrets store could not be read or written")

// Job is an Operation's job.
type Job struct {
	Name, UID string
	Spec      v1.OperationSpec
	// Status is the Operation's status when the job started, which a resume reads: the rotation
	// it runs, the cutoff it recorded, the nodes it renewed.
	Status v1.OperationStatus
	// Begin begins a new rotation; false goes on with the one the store records.
	Begin bool
	// Refresh runs a succeeded run Operation's operation again, with its arguments and into its
	// outputs, because a rotation made them stale.
	Refresh bool
}

// Env is what a job runs with: its cluster, the cluster's store, and where its progress goes. The
// controller builds one per job from the cluster's objects; tests build one of simulated nodes.
type Env struct {
	Cluster *deliver.Cluster
	Nodes   flavor.Nodes
	// Dial connects to an installed node anew, for a flavor operation.
	Dial func(ctx context.Context, node string) (*client.Conn, error)
	// Call reaches an installed node with the credentials of the secrets s, for the rotation
	// driver: a rotation of the cluster CA changes them as it goes.
	Call func(ctx context.Context, s clustersecrets.Secrets, n rotation.Node, fn func(*client.Conn) error) error
	// Store is the cluster's run store, which the job's token goes into; Lease the cluster's
	// Lease the job holds.
	Store engine.Store
	Lease engine.Lease
	// Secrets is the store as the job read it, which update keeps current; SecretsName names it.
	Secrets     *clustersecrets.Secrets
	SecretsName string
	// Update reads the store again, has change change it, writes it unless change reported no
	// change, again after another writer's conflict, and returns what it wrote, or what it read.
	Update func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error)
	// Rotations is the store as a rotation.Store, for a rotation.
	Rotations rotation.Store
	// Outputs are the outputs the cluster's run Operations derive from its materials, which a
	// rotation's finish waits for while they are stale; nil tracks none.
	Outputs rotation.Outputs
	// WriteSecret writes data under key into the Secret name, which the Operation owns, for a
	// flavor operation's outputs.
	WriteSecret func(ctx context.Context, name, key string, data []byte) error
	// Executor names the job on the nodes, as controller/<pod>/<operation>.
	Executor string
	// Poll is the time between two Steps of a rotation that waits for nodes; Timeout bounds each
	// wait for a node and each call, as chalkctl rotate's --timeout.
	Poll, Timeout time.Duration
	// Disruption is how a disrupt Operation talks to its Machine; nil for the other kinds.
	// Overdue is how long a disruption may stay approved before the controller warns.
	Disruption Disruption
	Overdue    time.Duration
	// Progress hears the job's outcome so far; an error stops the job, as when the Operation is
	// gone. A job that must record something before it acts, as a revoke's cutoff, acts only once
	// Progress returned nil.
	Progress func(Outcome) error
	// Say and Warn hear the job's lines; nil drops them.
	Say, Warn func(format string, args ...any)
}

// Disruption is how a disrupt Operation talks to its Machine: the controller builds it, tests
// fake it.
type Disruption interface {
	// Requested is the reason of the Machine's disrupt request; "" for none.
	Requested(ctx context.Context) (string, error)
	// State is what status.disruption records: when the node was handed over and when its
	// request cleared after that; zero for not yet.
	State(ctx context.Context) (approved, returned time.Time, err error)
	// Approve sets the Machine's Disruption condition Approved and status.disruption.approved,
	// with the event DisruptionApproved; Returned sets Returning and status.disruption.returned,
	// with DisruptionReturned; Overdue records DisruptionOverdue.
	Approve(ctx context.Context, reason string) error
	// Recover stamps status.disruption.approved when the Machine's Disruption condition shows an
	// approval, Approved or Returning, that an attempt stopped before it could stamp, and returns
	// the stamp; zero when the Machine shows none. Approve writes the Machine first, so a class
	// never misses an approval the Operation records.
	Recover(ctx context.Context) (time.Time, error)
	Returned(ctx context.Context) error
	Overdue(ctx context.Context, since time.Duration) error
	// Store is the run store on status.disruption.record.
	Store() engine.Store
}

// Outcome is where a job leaves its Operation.
type Outcome struct {
	// Phase is where it ends: Succeeded, or Paused at a rotation's finish guards. A job that
	// returns an error sets none.
	Phase           v1.OperationPhase
	Reason, Message string
	// Fence is the token it took, as prod/43.
	Fence      string
	Last       string
	Rotation   *v1.OperationRotation
	Revocation *v1.OperationRevocation
	Renewed    []string
	Outputs    map[string]v1.OperationOutputStatus
	// Materials and Expires are what a flavor operation's run read and issued, for
	// status.materials and status.expires.
	Materials []v1.MaterialVersion
	Expires   *metav1.Time
}

// Refused is the error of a job that cannot succeed as asked, as a rotation of a target the
// cluster's images do not declare, or the unrevoke of a retired name: its Operation fails. Every
// other error is tried again.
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

// setup is the cluster's run setup, delivering from the job's store.
func (env *Env) setup() *runsetup.Setup {
	return &runsetup.Setup{Nodes: env.Nodes, Cluster: env.Cluster, Secrets: env.Secrets, SecretsName: env.SecretsName,
		Executor: env.Executor, Output: runsetup.Output{Say: env.say, Note: env.say, Warn: env.warn}}
}

// change is the job's cluster as a change of its lists: every job takes its token and runs the
// pending revocations through it, as chalkctl's commands do.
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

// fence takes the job's token on the cluster and runs its pending revocations, and returns the
// change that holds the token, ctx carrying it, and the token as status.fence says it.
func (env *Env) fence(ctx context.Context) (*revocation.Change, context.Context, string, error) {
	ch := env.change()
	if err := ch.Fence(ctx); err != nil {
		return nil, ctx, "", err
	}
	ch.RunPending(ctx)
	f, _ := ch.Token()
	return ch, ch.Context(ctx), f.String(), nil
}
