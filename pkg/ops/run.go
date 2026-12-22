package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/config"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/orchestration"
	"github.com/chalkos-dev/chalkos/pkg/sdk/operation"
)

// MaxStatusOutput is the largest output, in bytes, that can go into the Operation's status. Larger
// outputs need a Secret.
const MaxStatusOutput = 32 << 10

// Run runs an operation from the descriptor of the cluster's images, like chalkctl run. It writes
// the outputs to the Secrets and status fields in the spec, and returns the versions of the
// materials the operation derives from and the expiry of its certificate.
//
// Before anything runs, it refuses an unknown operation or a wrong mapping of outputs. An operation
// with a hook that writes takes the cluster's token first. If the operation fails after it started,
// the Operation fails and is not retried, because its hooks may already have changed something.
//
// A refresh (job.Refresh) does the same for existing outputs. It can be retried, because operations
// with derivesFrom only read. It returns *NotRefreshable if the images do not offer the operation
// any more.
func Run(ctx context.Context, env *Env, job Job) (Outcome, error) {
	var out Outcome
	refuse := func(err error) (Outcome, error) {
		if job.Refresh {
			return out, &NotRefreshable{Err: err}
		}
		return out, &Refused{Err: err}
	}
	spec, c := job.Spec.Run, env.Cluster
	flavorName, name, _ := strings.Cut(spec.Operation, "/")
	b, err := c.Bundle()
	if err != nil {
		return out, err
	}
	if b == nil || b.Descriptor == nil || b.Descriptor.Flavor != flavorName {
		return refuse(fmt.Errorf("the images of cluster %s carry no flavor %s", c.Name(), flavorName))
	}
	op, ok := b.Descriptor.Operations[name]
	if !ok {
		return refuse(fmt.Errorf("the images of cluster %s give the flavor %s no operation %s", c.Name(), flavorName, name))
	}
	check := CheckOutputs
	if job.Refresh {
		check = Refreshable
	}
	if err := check(spec.Operation, op, spec.Outputs); err != nil {
		return refuse(err)
	}
	args := map[string]any{}
	if spec.Args != nil {
		if err := json.Unmarshal(spec.Args.Raw, &args); err != nil {
			return refuse(fmt.Errorf("args: %w", err))
		}
	}
	documents := map[string][]config.Document{}
	for _, n := range c.NodeNames() {
		if documents[n], err = c.Documents(n); err != nil {
			return out, err
		}
	}
	if slices.ContainsFunc(op.Steps, func(st orchestration.OpStep) bool { return st.Hook != "" && b.Writes(st.Hook) }) {
		if _, ctx, out.Fence, err = env.fence(ctx); err != nil {
			return out, err
		}
	}
	sink := &outputs{ctx: ctx, mapping: spec.Outputs, write: env.WriteSecret, status: map[string]v1.OperationOutputStatus{}}
	res, err := operation.Run(ctx, operation.Request{
		Bundle: b, Name: name, Args: args, Cluster: c.Name(), Secrets: *env.Secrets, Documents: documents,
		Dial: env.Dial, Sink: sink, Log: lineWriter{say: env.say, last: &out.Last},
	})
	out.Outputs = sink.status
	switch {
	case err != nil && job.Refresh:
		return out, err
	case err != nil:
		return out, &Refused{Err: err}
	}
	out.Materials = APIVersions(res.Materials)
	if !res.Expires.IsZero() {
		e := metav1.NewTime(res.Expires)
		out.Expires = &e
	}
	out.Phase, out.Reason, out.Message = v1.OperationSucceeded, ReasonSucceeded, "ran "+spec.Operation
	if job.Refresh {
		out.Message = "ran " + spec.Operation + " again for its stale outputs"
	}
	return out, nil
}

// NotRefreshable means that the cluster's images have dropped the operation, one of its mapped
// outputs or its derivesFrom, so its outputs cannot be refreshed. The Operation stays Succeeded.
type NotRefreshable struct{ Err error }

func (e *NotRefreshable) Error() string { return e.Err.Error() }
func (e *NotRefreshable) Unwrap() error { return e.Err }

// Refreshable checks that a run Operation can run again to refresh stale outputs. The operation
// must derive from the cluster's materials, and the spec must map its outputs as CheckOutputs
// requires.
func Refreshable(name string, op orchestration.Operation, outputs map[string]v1.OperationOutput) error {
	if len(op.DerivesFrom) == 0 {
		return fmt.Errorf("%s declares no derivesFrom any more", name)
	}
	return CheckOutputs(name, op, outputs)
}

// APIVersions converts material versions from the SDK's type to the API's.
func APIVersions(vs []operation.MaterialVersion) []v1.MaterialVersion {
	var out []v1.MaterialVersion
	for _, v := range vs {
		out = append(out, v1.MaterialVersion{Name: v.Name, Issuer: v.Issuer, Trust: slices.Clone(v.Trust)})
	}
	return out
}

// SDKVersions converts recorded material versions from the API's type to the SDK's.
func SDKVersions(vs []v1.MaterialVersion) []operation.MaterialVersion {
	var out []operation.MaterialVersion
	for _, v := range vs {
		out = append(out, operation.MaterialVersion{Name: v.Name, Issuer: v.Issuer, Trust: slices.Clone(v.Trust)})
	}
	return out
}

// CheckOutputs checks that outputs maps exactly the outputs the operation declares, and that every
// credential goes to a Secret.
func CheckOutputs(name string, op orchestration.Operation, outputs map[string]v1.OperationOutput) error {
	declared := map[string]string{}
	for _, st := range op.Steps {
		if st.Output != nil {
			declared[st.Output.Name] = st.Output.Type
		}
	}
	var errs []error
	for _, o := range slices.Sorted(maps.Keys(declared)) {
		m, ok := outputs[o]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("the output %s is not mapped: name a secret or the status for it in spec.run.outputs", o))
		case declared[o] == orchestration.OutputCredential && m.Secret == nil:
			errs = append(errs, fmt.Errorf("the output %s is a credential, which goes to a Secret alone", o))
		}
	}
	for _, o := range slices.Sorted(maps.Keys(outputs)) {
		if _, ok := declared[o]; !ok {
			errs = append(errs, fmt.Errorf("%s declares no output %s", name, o))
		}
	}
	return errors.Join(errs...)
}

// outputs is the operation's Sink. It writes each output to the Secret or status field that the
// spec maps it to.
type outputs struct {
	ctx     context.Context
	mapping map[string]v1.OperationOutput
	write   func(ctx context.Context, name, key string, data []byte) error
	status  map[string]v1.OperationOutputStatus
}

func (o *outputs) Write(out orchestration.Output, text string, failed bool) (string, error) {
	if failed {
		return "", nil
	}
	m := o.mapping[out.Name]
	if m.Secret != nil {
		if err := o.write(o.ctx, m.Secret.Name, out.Name, []byte(text)); err != nil {
			return "", err
		}
		o.status[out.Name] = v1.OperationOutputStatus{SecretRef: m.Secret}
		return "Secret " + m.Secret.Name, nil
	}
	if len(text) > MaxStatusOutput {
		return "", fmt.Errorf("the output %s has %d bytes, more than the status takes (%d); map it to a Secret", out.Name, len(text), MaxStatusOutput)
	}
	o.status[out.Name] = v1.OperationOutputStatus{Value: text}
	return "status.outputs." + out.Name, nil
}

// lineWriter reports each line of the operation's trail and remembers the last one.
type lineWriter struct {
	say  func(format string, args ...any)
	last *string
}

func (w lineWriter) Write(p []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(p), "\n"), "\n") {
		w.say("%s", line)
		*w.last = line
	}
	return len(p), nil
}
