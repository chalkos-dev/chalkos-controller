package ops_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

func renewJob(r v1.RenewOperation) ops.Job {
	return ops.Job{Name: "op", UID: "uid-op", Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "lab"}, Renew: &r}}
}

// A renewal of every node takes a token of the cluster and gives each node a certificate from its
// node issuer. A resumed renewal skips the nodes that are already renewed.
func TestRenewEveryNode(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		job := renewJob(v1.RenewOperation{All: true})
		out, err := l.execute(t.Context(), job)
		if err != nil || out.Phase != v1.OperationSucceeded || !slices.Equal(out.Renewed, []string{"n1", "n2"}) || out.Fence == "" {
			t.Fatalf("%+v, %v", out, err)
		}
		var said []string
		l.env.Say = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
		job.Status.Renewed = []string{"n1"}
		if out, err = l.execute(t.Context(), job); err != nil || !slices.Equal(out.Renewed, []string{"n1", "n2"}) {
			t.Fatalf("resume: %+v, %v", out, err)
		}
		if !slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "n2 serves a new node certificate") }) ||
			slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, "n1 serves") }) {
			t.Fatalf("the resume renewed n1 again or n2 not: %q", said)
		}
	})
}

// A renewal of a node that is not in the cluster is refused before a token is taken.
func TestRenewRefusesAnUnknownNode(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		out, err := l.execute(t.Context(), renewJob(v1.RenewOperation{Nodes: []string{"n1", "n9"}}))
		var refused *ops.Refused
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "n9: no node of cluster lab") || out.Fence != "" {
			t.Fatalf("%+v, %v", out, err)
		}
	})
}
