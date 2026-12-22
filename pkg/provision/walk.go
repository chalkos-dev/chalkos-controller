package provision

import (
	"context"
	"errors"
	"fmt"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrPending is returned by a Visit if the objects of a resource are not known yet, for example
// because the object of an externalRef does not exist.
var ErrPending = errors.New("pending")

// Visit handles the objects that the graph rendered for a resource. It applies the objects of a
// template and reads the objects of a ref. It returns the live objects, which later resources can
// read.
type Visit func(ctx context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error)

// Walk is the result of evaluating a graph once.
type Walk struct {
	// Resolved are the live objects of each template and ref the walk visited.
	Resolved map[string][]*unstructured.Unstructured
	// Pending are the resources whose data is not there yet, or whose dependencies are pending or
	// not ready. They are in dependency order.
	Pending []string
	// NotReady are the visited resources whose readyWhen is not true yet.
	NotReady []string
	// Ignored are the resources left out by includeWhen.
	Ignored []string
	// Waves is the layer of each resource: one more than the highest layer among its dependencies.
	Waves map[string]int32
}

// soft reports whether err only means that data is not there yet.
func soft(err error) bool {
	return errors.Is(err, krort.ErrDataPending) || errors.Is(err, krort.ErrWaitingForReadiness) || errors.Is(err, ErrPending)
}

// WalkGraph renders the runtime's resources in dependency order and calls visit for each, like
// KRO's executor. It does not apply anything itself.
//
// A resource is pending if its dependencies are not ready or its CEL reads data that is not there
// yet. If a resource cannot be rendered at all, the walk continues, and WalkGraph returns all such
// errors joined.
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
			// For a ref with a selector, the only desired object is the selector. There is nothing
			// to match the live objects to.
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

// publish stores the objects in the runtime's scope under the resource's id, like KRO's executor. A
// collection becomes a list, anything else a single object.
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
