package provision

import (
	"context"
	"errors"
	"fmt"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrPending is what a Visit returns for a resource whose objects cannot be known yet, such as an
// externalRef whose object does not exist.
var ErrPending = errors.New("pending")

// Visit does what a resource's objects need, given what the graph rendered for them: a template's
// it applies, a ref's it reads. It returns their live state, which later resources read.
type Visit func(ctx context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error)

// Walk is one evaluation of a graph.
type Walk struct {
	// Resolved are the live objects of each template and ref the walk visited.
	Resolved map[string][]*unstructured.Unstructured
	// Pending are the resources whose data is not there yet, or whose dependencies are pending
	// or not ready, in dependency order.
	Pending []string
	// NotReady are the visited resources whose readyWhen does not hold yet.
	NotReady []string
	// Ignored are the resources an includeWhen leaves out.
	Ignored []string
	// Waves are each resource's layer: one more than the highest of the resources it reads.
	Waves map[string]int32
}

// soft reports whether err only says that data is not there yet.
func soft(err error) bool {
	return errors.Is(err, krort.ErrDataPending) || errors.Is(err, krort.ErrWaitingForReadiness) || errors.Is(err, ErrPending)
}

// WalkGraph renders the runtime's resources in dependency order and visits each, as KRO's
// executor walks a graph, without applying anything itself. A resource whose dependencies are
// not ready waits; one whose CEL reads data that is not there yet is pending. The errors of
// resources that cannot render at all are joined; the walk goes on past them.
func WalkGraph(ctx context.Context, rt *krort.Runtime, visit Visit) (Walk, error) {
	w := Walk{Resolved: map[string][]*unstructured.Unstructured{}, Waves: map[string]int32{}}
	ready := map[string]bool{}
	var errs []error
	for _, n := range rt.Nodes() {
		id := n.ID()
		var wave int32
		for _, dep := range n.Spec().HardDepIDs() {
			wave = max(wave, w.Waves[dep])
		}
		w.Waves[id] = wave + 1
		if _, blocked := n.FirstUnreadyDep(ready); blocked {
			w.Pending = append(w.Pending, id)
			continue
		}
		ignored, err := n.IsIgnored()
		switch {
		case soft(err):
			w.Pending = append(w.Pending, id)
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("resource %s: %w", id, err))
			continue
		case ignored:
			w.Ignored = append(w.Ignored, id)
			ready[id] = true
			continue
		}
		desired, err := n.Resolve()
		if soft(err) {
			w.Pending = append(w.Pending, id)
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("resource %s: %w", id, err))
			continue
		}
		live := desired
		if n.Kind() != compiler.NodeKindDef {
			if live, err = visit(ctx, n, desired); soft(err) {
				w.Pending = append(w.Pending, id)
				continue
			} else if err != nil {
				errs = append(errs, fmt.Errorf("resource %s: %w", id, err))
				continue
			}
			w.Resolved[id] = live
		}
		if n.Kind() == compiler.NodeKindRef && n.IsCollection() {
			// A selector ref's one desired object is the selector, not an item to align to.
			desired = nil
		}
		n.SetObserved(live, desired)
		publish(rt, n, n.Observed())
		if err := n.CheckReadiness(); soft(err) {
			w.NotReady = append(w.NotReady, id)
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("resource %s: %w", id, err))
			continue
		}
		ready[id] = true
	}
	return w, errors.Join(errs...)
}

// publish puts the objects into the runtime's scope under the resource's id: a list for a
// collection, the one object otherwise, as KRO's executor does.
func publish(rt *krort.Runtime, n *krort.Node, objs []*unstructured.Unstructured) {
	if n.IsCollection() {
		list := make([]any, 0, len(objs))
		for _, o := range objs {
			list = append(list, o.Object)
		}
		rt.Set(n.ID(), list)
		return
	}
	if len(objs) > 0 {
		rt.Set(n.ID(), objs[0].Object)
	}
}
