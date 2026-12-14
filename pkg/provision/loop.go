package provision

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Loop applies a Provision's evaluation: it creates and updates the objects the graph renders
// with server-side apply, keeps the objects of pending resources as they are, and removes what
// left the graph in order.
type Loop struct {
	// Client writes the objects.
	Client client.Client
	// Reader reads them past any cache, so no informer starts for the kinds a class names.
	Reader client.Reader
	// Discovery tells which versions the API server serves now, for removal, which reads an
	// object through a served one once its recorded version is retired.
	Discovery discovery.DiscoveryInterface
}

// Result is what one pass of the loop did.
type Result struct {
	// Inventory is the Provision's inventory after the pass.
	Inventory []api.ProvisionObject
	// Pending and NotReady are the graph's resources as WalkGraph reports them.
	Pending, NotReady []string
	// Removing is how many objects are being removed.
	Removing int
	// Held are why objects that left the graph stay.
	Held []string
	// Gone are Machines someone else deleted, which the loop does not make again.
	Gone []string
	// Conflicts are objects of a name the graph renders, or of an entry being removed, that are
	// not the Provision's, which the loop leaves alone: "<Kind> <name> (<why>)". A conflict of an
	// entry being removed holds the removal.
	Conflicts []string
	// AddressChanged are installed Machines whose class rendered another address; each keeps
	// its address, and its member is replaced.
	AddressChanged []AddressChange
}

// AddressChange is a Machine whose class rendered another address for its installed node.
type AddressChange struct{ Machine, From, To string }

// fieldManager is the field manager of a Provision's objects.
func fieldManager(p *api.Provision) string { return "fleet.chalkos.dev/provision/" + p.Name }

// key identifies an object of the inventory: its group, kind and name. The version is how the
// loop reads the object, not which object it is: a class that moves an object to another served
// version of its kind names the same object.
type key struct {
	gk   schema.GroupKind
	name string
}

func keyOf(o api.ProvisionObject) key { return key{gkOf(o), o.Name} }

// Reconcile evaluates rt, applies what resolved, and removes what is in last but not in the
// evaluation, unless its resource is pending.
func (l *Loop) Reconcile(ctx context.Context, p *api.Provision, rt *krort.Runtime, last []api.ProvisionObject) (Result, error) {
	var res Result
	lastByKey := map[key]api.ProvisionObject{}
	for _, o := range last {
		lastByKey[keyOf(o)] = o
	}
	applied := map[key]api.ProvisionObject{}
	visit := func(ctx context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		if n.Kind() == compiler.NodeKindRef {
			return l.read(ctx, p, desired[0])
		}
		var live []*unstructured.Unstructured
		for _, obj := range desired {
			// KRO aligns a collection's live objects to what it rendered by apiVersion, kind,
			// namespace and name: the rendered object gets the namespace the live one has.
			obj.SetNamespace(p.Namespace)
			got, entry, err := l.apply(ctx, p, n.ID(), obj.DeepCopy(), lastByKey, &res)
			if err != nil {
				return nil, err
			}
			if entry != nil {
				applied[keyOf(*entry)] = *entry
			}
			if got != nil {
				live = append(live, got)
			}
		}
		return live, nil
	}
	w, err := WalkGraph(ctx, rt, visit)
	res.Pending, res.NotReady = w.Pending, w.NotReady
	for k, e := range applied {
		e.Wave = w.Waves[e.Node]
		applied[k] = e
	}
	if err != nil {
		// Resources that cannot render keep their objects: they count as pending for removal.
		for _, o := range last {
			if _, ok := applied[keyOf(o)]; !ok && !slices.Contains(res.Pending, o.Node) {
				res.Pending = append(res.Pending, o.Node)
			}
		}
	}
	var leaving []api.ProvisionObject
	inventory := slices.Collect(maps.Values(applied))
	for _, o := range last {
		if _, ok := applied[keyOf(o)]; ok {
			continue
		}
		if slices.Contains(res.Pending, o.Node) && !o.Removing {
			inventory = append(inventory, o)
			continue
		}
		o.Removing = true
		leaving = append(leaving, o)
	}
	remaining, rerr := l.remove(ctx, p, leaving, &res)
	inventory = append(inventory, remaining...)
	res.Removing = len(remaining)
	slices.SortFunc(inventory, func(a, b api.ProvisionObject) int {
		return cmp.Or(cmp.Compare(a.Wave, b.Wave), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	res.Inventory = inventory
	return res, errors.Join(err, rerr)
}

// Remove removes every object of the inventory, as for a deleted Provision.
func (l *Loop) Remove(ctx context.Context, p *api.Provision, last []api.ProvisionObject) (Result, error) {
	var res Result
	objs := slices.Clone(last)
	for i := range objs {
		objs[i].Removing = true
	}
	remaining, err := l.remove(ctx, p, objs, &res)
	res.Inventory, res.Removing = remaining, len(remaining)
	return res, err
}

// read reads a ref's objects in the Provision's namespace: one by name, or a list by selector.
func (l *Loop) read(ctx context.Context, p *api.Provision, ref *unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	if name := ref.GetName(); name != "" {
		live := &unstructured.Unstructured{}
		live.SetGroupVersionKind(ref.GroupVersionKind())
		if err := l.Reader.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: name}, live); apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%s %s does not exist: %w", ref.GetKind(), name, ErrPending)
		} else if err != nil {
			return nil, err
		}
		return []*unstructured.Unstructured{live}, nil
	}
	raw, _, _ := unstructured.NestedMap(ref.Object, "metadata", "selector")
	sel := labels.Everything()
	if raw != nil {
		ls, err := compiler.DecodeLabelSelector(raw)
		if err != nil {
			return nil, err
		}
		if sel, err = metav1.LabelSelectorAsSelector(ls); err != nil {
			return nil, err
		}
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(ref.GroupVersionKind())
	if err := l.Reader.List(ctx, list, client.InNamespace(p.Namespace), client.MatchingLabelsSelector{Selector: sel}); err != nil {
		return nil, err
	}
	out := make([]*unstructured.Unstructured, len(list.Items))
	for i := range list.Items {
		out[i] = &list.Items[i]
	}
	return out, nil
}

// apply makes one rendered object live, with the provision label and, on Machines and
// Endpoints, the cluster label. decideApply decides whether it creates, updates, retains or
// refuses the object; apply reads the live object for it and makes the write. It returns the live
// object, nil when the loop leaves it out of this pass, and the inventory entry, nil when the
// object leaves the inventory.
func (l *Loop) apply(ctx context.Context, p *api.Provision, node string, obj *unstructured.Unstructured, last map[key]api.ProvisionObject, res *Result) (*unstructured.Unstructured, *api.ProvisionObject, error) {
	lbls := obj.GetLabels()
	if lbls == nil {
		lbls = map[string]string{}
	}
	lbls[api.LabelProvision] = p.Name
	gk := obj.GroupVersionKind().GroupKind()
	if gk == machineGK || gk == endpointGK {
		cluster, _, _ := unstructured.NestedString(obj.Object, "spec", "clusterRef", "name")
		lbls[v1.LabelCluster] = cluster
	}
	obj.SetLabels(lbls)
	entry := api.ProvisionObject{APIVersion: obj.GetAPIVersion(), Kind: obj.GetKind(), Name: obj.GetName(), Node: node}
	var prev *api.ProvisionObject
	if o, ok := last[keyOf(entry)]; ok {
		prev = &o
	}
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(obj.GroupVersionKind())
	if err := l.Reader.Get(ctx, client.ObjectKeyFromObject(obj), live); apierrors.IsNotFound(err) {
		live = nil
	} else if err != nil {
		return nil, nil, err
	}
	var moved *AddressChange
	if gk == machineGK && live != nil {
		rendered, _, _ := unstructured.NestedString(obj.Object, "spec", "address")
		was, _, _ := unstructured.NestedString(live.Object, "spec", "address")
		if rendered != "" && was != "" && rendered != was && ranInstalled(live) {
			// The Machine keeps the address its node was installed and joined under, which a
			// restarted VM may have lost; the member is replaced instead.
			if err := unstructured.SetNestedField(obj.Object, was, "spec", "address"); err != nil {
				return nil, nil, err
			}
			moved = &AddressChange{Machine: obj.GetName(), From: was, To: rendered}
		}
	}
	raw, err := json.Marshal(obj.Object)
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(raw)
	entry.Hash = hex.EncodeToString(sum[:])
	d := decideApply(ownerOf(p), rendered{gk: gk, hash: entry.Hash, object: obj.Object}, prev, live)
	switch d.action {
	case gone:
		res.Gone = append(res.Gone, obj.GetName())
		return nil, nil, nil
	case conflict:
		res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s %s (%s)", obj.GetKind(), obj.GetName(), d.reason))
		if prev == nil {
			return nil, nil, nil
		}
		// The entry stays, so the object that replaced the Provision's is never adopted, and the
		// Provision's is made again once the replacement is gone.
		kept := *prev
		kept.Node, kept.Removing = node, false
		return nil, &kept, nil
	}
	if moved != nil {
		res.AddressChanged = append(res.AddressChanged, *moved)
	}
	if d.action == retain {
		entry.UID, entry.Generation = d.uid, live.GetGeneration()
		return live, &entry, nil
	}
	// The uid makes the apply fail, rather than take over, if another object took the name
	// since the read.
	obj.SetUID(d.uid)
	// Apply decodes the server's answer into obj, which is then the live object.
	if err := l.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj), client.FieldOwner(fieldManager(p)), client.ForceOwnership); err != nil {
		return nil, nil, fmt.Errorf("apply %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	entry.UID, entry.Generation = obj.GetUID(), obj.GetGeneration()
	return obj, &entry, nil
}

// ranInstalled reports whether the controller ever read the Machine's node as an installed node,
// by the same rule as the Machine reconciler's: its status has a root hash or a certificate
// expiry.
func ranInstalled(m *unstructured.Unstructured) bool {
	root, _, _ := unstructured.NestedString(m.Object, "status", "os", "rootHash")
	_, expires, _ := unstructured.NestedFieldNoCopy(m.Object, "status", "os", "certificateNotAfter")
	return root != "" || expires
}
