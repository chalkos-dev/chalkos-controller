// The comments // --8<-- mark the section the docs include.

package controllers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// FinalizerProvision keeps a deleted Provision until all objects created by its graph are gone.
const FinalizerProvision = "fleet.chalkos.dev/provision"

// Reasons of a Provision's Ready condition. ReasonRemoving is used too, while objects are removed
// because they left the graph or the Provision was deleted.
const (
	// ReasonClassNotReady: the Provision's class is missing, or its Ready condition is not True
	// for its current spec.
	ReasonClassNotReady = "ClassNotReady"
	// ReasonNoPool: the Provision's pool does not exist.
	ReasonNoPool = "NoPool"
	// ReasonValuesInvalid: the Provision's values do not match the class's schema.
	ReasonValuesInvalid = "ValuesInvalid"
	// ReasonGraphFailed: the graph could not be rendered, or an object could not be applied or
	// removed.
	ReasonGraphFailed = "GraphFailed"
	// ReasonConflict: objects with names from the graph, or of entries being removed, exist but do
	// not belong to the Provision. Either it never created them, or they replaced the ones it
	// created. Removal waits until they are gone.
	ReasonConflict = "Conflict"
	// ReasonPending: some resources of the graph are waiting for data or are not ready.
	ReasonPending = "Pending"
	// ReasonReplacing: a member is being replaced; its replacement has not joined yet.
	ReasonReplacing = "Replacing"
	// ReasonJoining: the Machines of some members are not running yet.
	ReasonJoining = "Joining"
	// ReasonProvisioned: every object of the graph is applied, and every member is running.
	ReasonProvisioned = "Provisioned"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions/finalizers,verbs=update
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=endpoints,verbs=get;list;watch;create;update;patch;delete

// ProvisionReconciler maintains a Provision's members and the objects that its class's graph
// renders. It removes them when the Provision is deleted.
type ProvisionReconciler struct {
	Client client.Client
	// Reader reads the Provision and its class's objects past the manager's cache. For externalRefs,
	// the cache only has metadata, which is enough for the watch.
	Reader client.Reader
	// Discovery tells which API versions the server currently serves. Removal needs this.
	Discovery discovery.DiscoveryInterface
	Recorder  events.EventRecorder
	Engine    *provision.Engine
	// Poll is how soon a Provision is evaluated again while something is pending, not ready or
	// being removed. Resync is the interval otherwise. A change of an object that the class reads
	// through an externalRef triggers an evaluation immediately.
	Poll, Resync time.Duration

	refs *refWatches
}

func (r *ProvisionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	c, err := ctrl.NewControllerManagedBy(mgr).
		Named("provision").
		For(&api.Provision{}, specChanged).
		Watches(&api.ProvisionClass{}, handler.EnqueueRequestsFromMapFunc(r.ofClass)).
		Watches(&v1.Machine{}, handler.EnqueueRequestsFromMapFunc(byProvisionLabel)).
		Watches(&v1.Endpoint{}, handler.EnqueueRequestsFromMapFunc(byProvisionLabel)).
		Watches(&v1.MachinePool{}, inNamespace(r.Client, func() client.ObjectList { return &api.ProvisionList{} }), specChanged).
		Watches(&v1.Cluster{}, inNamespace(r.Client, func() client.ObjectList { return &api.ProvisionList{} }), specChanged).
		Build(r)
	if err != nil {
		return err
	}
	r.refs = &refWatches{ctrl: c, cache: mgr.GetCache(), client: r.Client}
	return nil
}

// byProvisionLabel maps an object to the Provision in its label.
func byProvisionLabel(_ context.Context, o client.Object) []reconcile.Request {
	if name := o.GetLabels()[api.LabelProvision]; name != "" {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	}
	return nil
}

// ofClass maps a class to its Provisions in all namespaces. Changes of the class's status count
// too, because a Provision waits for its class's Ready condition.
func (r *ProvisionReconciler) ofClass(ctx context.Context, o client.Object) []reconcile.Request {
	var l api.ProvisionList
	if err := r.Client.List(ctx, &l); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Provisions")
		return nil
	}
	var out []reconcile.Request
	for _, p := range l.Items {
		if p.Spec.ClassRef.Name == o.GetName() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&p)})
		}
	}
	return out
}

func (r *ProvisionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// The cache may not have the members and the inventory that the last reconcile recorded. A
	// reconcile that starts without them would pick new members and forget the objects of the old
	// ones.
	var p api.Provision
	if err := r.Reader.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	loop := &provision.Loop{Client: r.Client, Reader: r.Reader, Discovery: r.Discovery}
	if !p.DeletionTimestamp.IsZero() {
		return r.deleted(ctx, &p, loop)
	}
	if controllerutil.AddFinalizer(&p, FinalizerProvision) {
		if err := r.Client.Update(ctx, &p); err != nil {
			return ctrl.Result{}, err
		}
	}
	if p.Spec.Paused {
		return ctrl.Result{}, nil
	}
	before := p.DeepCopy()
	var class api.ProvisionClass
	if err := r.Client.Get(ctx, client.ObjectKey{Name: p.Spec.ClassRef.Name}, &class); client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, err
	} else if err != nil || class.Status.ObservedGeneration != class.Generation ||
		!meta.IsStatusConditionTrue(class.Status.Conditions, v1.ConditionReady) {
		return r.notReady(ctx, before, &p, ReasonClassNotReady, fmt.Sprintf("ProvisionClass %s is missing or not Ready", p.Spec.ClassRef.Name))
	}
	// If a watch cannot be started, the resync still notices changes of that kind.
	if err := r.refs.ensure(&class); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "watch the objects the class reads", "class", class.Name)
	}
	chalkos := provision.Chalkos{}
	if p.Spec.PoolRef != nil {
		var mp v1.MachinePool
		if err := r.Client.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: p.Spec.PoolRef.Name}, &mp); apierrors.IsNotFound(err) {
			return r.notReady(ctx, before, &p, ReasonNoPool, fmt.Sprintf("MachinePool %s does not exist", p.Spec.PoolRef.Name))
		} else if err != nil {
			return ctrl.Result{}, err
		}
		chalkos.Cluster, chalkos.Pool = mp.Spec.ClusterRef.Name, mp.Name
		// Record the next members before creating anything for them. Otherwise a later reconcile
		// could choose another name for the same replica.
		if err := r.members(ctx, &p); err != nil {
			return ctrl.Result{}, err
		}
		chalkos.Members = provision.Active(p.Status.Members)
	} else {
		chalkos.Cluster = p.Spec.ClusterRef.Name
	}
	inst, err := provision.Instance(&class, &p, chalkos)
	if err != nil {
		return r.notReady(ctx, before, &p, ReasonValuesInvalid, err.Error())
	}
	rt, err := r.Engine.Runtime(&class, inst)
	if err != nil {
		return r.notReady(ctx, before, &p, ReasonGraphFailed, err.Error())
	}
	res, loopErr := loop.Reconcile(ctx, &p, rt, p.Status.Inventory)
	return r.status(ctx, before, &p, res, loopErr)
}

// members computes the next state of the Provision's members and writes it to the status. If the
// Provision has changed since p was read, it returns a conflict and writes nothing.
//
// Only this write is locked. The later writes record objects that already exist, and a conflict
// would lose them.
func (r *ProvisionReconciler) members(ctx context.Context, p *api.Provision) error {
	var l v1.MachineList
	if err := r.Client.List(ctx, &l, client.InNamespace(p.Namespace), client.MatchingLabels{api.LabelProvision: p.Name}); err != nil {
		return err
	}
	machines := map[string]provision.MachineState{}
	for _, m := range l.Items {
		machines[m.Name] = provision.MachineState{
			Exists: true, Deleting: m.DeletionTimestamp != nil, Running: m.Status.Phase == v1.MachineRunning,
			Joined:  meta.IsStatusConditionTrue(m.Status.Conditions, api.ConditionJoined),
			Replace: replaceReason(&m),
		}
	}
	// A removed member counts as gone once its Machine is gone and nothing in the inventory is
	// still being removed.
	removing := slices.ContainsFunc(p.Status.Inventory, func(o api.ProvisionObject) bool { return o.Removing })
	gone := func(name string) bool { _, exists := machines[name]; return !exists && !removing }
	taken := func(name string) bool {
		_, exists := machines[name]
		return exists || slices.ContainsFunc(p.Status.Members, func(m api.ProvisionMember) bool { return m.Name == name })
	}
	newName := func() string {
		for {
			if name := p.Name + "-" + utilrand.String(5); !taken(name) {
				return name
			}
		}
	}
	next := provision.Members(p.Status.Members, int(ptr.Deref(p.Spec.Replicas, 0)), machines, gone, newName)
	if !equality.Semantic.DeepEqual(next, p.Status.Members) {
		before := p.DeepCopy()
		p.Status.Members = next
		if err := patchStatus(ctx, r.Client, p, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), before.Status, p.Status); err != nil {
			return err
		}
		r.replaceEvents(p, before.Status.Members, next)
	}
	return r.replacements(ctx, p, l.Items)
}

// replaceEvents records a Surge event for each new replacement member between have and next, and a
// Replaced event for each member that is now removed because its replacement joined.
func (r *ProvisionReconciler) replaceEvents(p *api.Provision, have, next []api.ProvisionMember) {
	was := map[string]api.ProvisionMember{}
	for _, m := range have {
		was[m.Name] = m
	}
	for _, m := range next {
		old, existed := was[m.Name]
		switch {
		case m.Replaces != "" && !existed:
			r.Recorder.Eventf(p, nil, corev1.EventTypeNormal, "Surge", "Replace", "%s replaces %s: %s", m.Name, m.Replaces, reasonOf(next, m.Replaces))
		case m.State == api.MemberRemoving && existed && old.State != api.MemberRemoving && m.ReplaceReason != "":
			if s := surgeFor(next, m.Name); s != nil && s.State == api.MemberRunning {
				r.Recorder.Eventf(p, nil, corev1.EventTypeNormal, "Replaced", "Replace", "%s joined; %s is removed", s.Name, m.Name)
			}
		}
	}
}

// replacements updates the Replacement condition of each member's Machine and records
// ReplaceRequested when a request is new. A Machine without a request or a started replacement does
// not have the condition.
func (r *ProvisionReconciler) replacements(ctx context.Context, p *api.Provision, machines []v1.Machine) error {
	members := map[string]api.ProvisionMember{}
	for _, m := range p.Status.Members {
		members[m.Name] = m
	}
	// The member that is currently being replaced. Other members with a request wait for it.
	busy := ""
	for _, m := range p.Status.Members {
		if old, ok := members[m.Replaces]; ok && m.State != api.MemberRemoving && old.State != api.MemberRemoving {
			busy = old.Name
			break
		}
	}
	for i := range machines {
		m := &machines[i]
		member, ok := members[m.Name]
		if !ok || m.DeletionTimestamp != nil {
			continue
		}
		reason := cmp.Or(member.ReplaceReason, replaceReason(m))
		var want *metav1.Condition
		if reason != "" {
			want = &metav1.Condition{Type: api.ConditionReplacement, Status: metav1.ConditionTrue}
			s := surgeFor(p.Status.Members, m.Name)
			switch {
			case member.State == api.MemberRemoving && s != nil && s.State == api.MemberRunning:
				want.Reason, want.Message = api.ReplacementRemoving, s.Name+" joined; the member is removed"
			case member.State == api.MemberRemoving:
				want.Reason, want.Message = api.ReplacementRemoving, "the Provision scales down; the member is removed"
			case s != nil:
				want.Reason, want.Message = api.ReplacementSurging, s.Name+" joins: "+reason
			case busy != "":
				want.Reason, want.Message = api.ReplacementRequested, "waits: "+busy+" is being replaced"
			default:
				want.Reason, want.Message = api.ReplacementRequested, "waits for its replacement to be made"
			}
		}
		have := meta.FindStatusCondition(m.Status.Conditions, api.ConditionReplacement)
		switch {
		case want == nil && have == nil:
			continue
		case want != nil && have != nil && have.Status == want.Status && have.Reason == want.Reason && have.Message == want.Message:
			continue
		case want != nil && have == nil:
			r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "ReplaceRequested", "Replace", "%s: %s", replaceSource(m), reason)
		}
		if err := setMachineStatus(ctx, r.Client, client.ObjectKeyFromObject(m), func(now *v1.Machine) {
			if want == nil {
				meta.RemoveStatusCondition(&now.Status.Conditions, api.ConditionReplacement)
				return
			}
			condition(now, want.Type, want.Status, want.Reason, want.Message)
		}); err != nil {
			return err
		}
	}
	return nil
}

// surgeFor returns the member that replaces name and is not being removed, or nil.
func surgeFor(members []api.ProvisionMember, name string) *api.ProvisionMember {
	i := slices.IndexFunc(members, func(m api.ProvisionMember) bool { return m.Replaces == name && m.State != api.MemberRemoving })
	if i < 0 {
		return nil
	}
	return &members[i]
}

// reasonOf returns the ReplaceReason of the member name.
func reasonOf(members []api.ProvisionMember, name string) string {
	if i := slices.IndexFunc(members, func(m api.ProvisionMember) bool { return m.Name == name }); i >= 0 {
		return members[i].ReplaceReason
	}
	return ""
}

// replaceSource describes where the Machine's replace request comes from.
func replaceSource(m *v1.Machine) string {
	if m.Annotations[api.AnnotationReplace] != "" {
		return "requested with " + api.AnnotationReplace
	}
	if m.Annotations[api.AnnotationReplaceRequested] != "" {
		return "requested by the class with " + api.AnnotationReplaceRequested
	}
	return "recorded by the controller"
}

// --8<-- [start:replace-reason]

// replaceReason returns the reason of the Machine's replace request, or "" if there is none. A
// user's annotation takes precedence over the class's. If the user set it to "true", the reason
// mentions the annotation instead.
func replaceReason(m *v1.Machine) string {
	switch v := m.Annotations[api.AnnotationReplace]; v {
	case "":
	case "true":
		return "requested with " + api.AnnotationReplace
	default:
		return v
	}
	return m.Annotations[api.AnnotationReplaceRequested]
}

// --8<-- [end:replace-reason]

// deleted removes every object of a deleted Provision and then drops its finalizer.
func (r *ProvisionReconciler) deleted(ctx context.Context, p *api.Provision, loop *provision.Loop) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(p, FinalizerProvision) {
		return ctrl.Result{}, nil
	}
	before := p.DeepCopy()
	res, err := loop.Remove(ctx, p, p.Status.Inventory)
	if err == nil && len(res.Inventory) == 0 {
		controllerutil.RemoveFinalizer(p, FinalizerProvision)
		return ctrl.Result{}, r.Client.Update(ctx, p)
	}
	p.Status.Inventory = res.Inventory
	cond := readyCondition(metav1.ConditionFalse, ReasonRemoving, removingMessage(res))
	switch {
	case err != nil:
		cond = readyCondition(metav1.ConditionFalse, ReasonGraphFailed, err.Error())
	case len(res.Conflicts) > 0:
		// Keep the finalizer. The inventory still lists the objects that the removal waits for.
		cond = conflictCondition(res)
	}
	cond.ObservedGeneration = p.Generation
	meta.SetStatusCondition(&p.Status.Conditions, cond)
	// Save the inventory even if the removal failed, so that the next pass knows what is left.
	if perr := patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status); perr != nil || err != nil {
		return ctrl.Result{}, errors.Join(err, perr)
	}
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

// notReady writes why the Provision cannot be evaluated to its status and tries again after Poll.
func (r *ProvisionReconciler) notReady(ctx context.Context, before, p *api.Provision, reason, msg string) (ctrl.Result, error) {
	p.Status.ObservedGeneration = p.Generation
	cond := readyCondition(metav1.ConditionFalse, reason, msg)
	cond.ObservedGeneration = p.Generation
	meta.SetStatusCondition(&p.Status.Conditions, cond)
	return ctrl.Result{RequeueAfter: r.Poll}, patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status)
}

// removingMessage says how many objects are being removed and why some of them are still there.
func removingMessage(res provision.Result) string {
	msg := fmt.Sprintf("removing %d objects", res.Removing)
	if len(res.Held) > 0 {
		msg += "; " + strings.Join(res.Held, "; ")
	}
	return msg
}

// conflictCondition is the Ready condition that lists the objects the loop did not touch because
// they belong to someone else.
func conflictCondition(res provision.Result) metav1.Condition {
	return readyCondition(metav1.ConditionFalse, ReasonConflict,
		"objects of these names exist and are not the Provision's: "+strings.Join(res.Conflicts, ", "))
}

// provisionReady returns the Ready condition after a pass of the loop. If several things are wrong,
// it reports the most urgent one.
func provisionReady(p *api.Provision, res provision.Result, loopErr error) metav1.Condition {
	switch {
	case loopErr != nil:
		return readyCondition(metav1.ConditionFalse, ReasonGraphFailed, loopErr.Error())
	case len(res.Conflicts) > 0:
		return conflictCondition(res)
	case len(res.Pending) > 0 || len(res.NotReady) > 0:
		return readyCondition(metav1.ConditionFalse, ReasonPending, "waiting for "+strings.Join(slices.Concat(res.Pending, res.NotReady), ", "))
	case res.Removing > 0:
		return readyCondition(metav1.ConditionFalse, ReasonRemoving, removingMessage(res))
	case replacing(p) != "":
		return readyCondition(metav1.ConditionFalse, ReasonReplacing, replacing(p))
	case p.Status.ReadyReplicas < p.Status.Replicas:
		return readyCondition(metav1.ConditionFalse, ReasonJoining, fmt.Sprintf("%d of %d members run", p.Status.ReadyReplicas, p.Status.Replicas))
	}
	return readyCondition(metav1.ConditionTrue, ReasonProvisioned, "every object of the graph is applied, and every member runs")
}

// replacing describes which member is being replaced, why, and how far its replacement is, or
// returns "".
func replacing(p *api.Provision) string {
	for _, m := range p.Status.Members {
		if m.State == api.MemberRemoving {
			continue
		}
		if s := surgeFor(p.Status.Members, m.Name); s != nil {
			how := "joins"
			if s.State == api.MemberPending {
				how = "is being made"
			}
			return fmt.Sprintf("replacing %s (%s): %s %s", m.Name, m.ReplaceReason, s.Name, how)
		}
	}
	return ""
}

// addressChanged handles installed Machines for which the class now renders another address. It
// records this as the member's ReplaceReason, so that the next pass replaces the member, and
// records an AddressChanged event on the Machine. Members that are already being replaced or
// removed are skipped. It reports whether it recorded any.
func (r *ProvisionReconciler) addressChanged(ctx context.Context, p *api.Provision, changes []provision.AddressChange) bool {
	recorded := false
	for _, c := range changes {
		i := slices.IndexFunc(p.Status.Members, func(m api.ProvisionMember) bool { return m.Name == c.Machine })
		if i < 0 || p.Status.Members[i].ReplaceReason != "" || p.Status.Members[i].State == api.MemberRemoving {
			continue
		}
		p.Status.Members[i].ReplaceReason = fmt.Sprintf("address changed from %s to %s", c.From, c.To)
		recorded = true
		var m v1.Machine
		if err := r.Client.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: c.Machine}, &m); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "read the Machine whose address changed", "machine", c.Machine)
			continue
		}
		r.Recorder.Eventf(&m, nil, corev1.EventTypeWarning, "AddressChanged", "Replace",
			"the class renders %s for the installed node at %s; the machine keeps its address and is replaced", c.To, c.From)
	}
	return recorded
}

// status writes the result of a pass of the loop, even of a failed one, and decides when to run the
// next.
func (r *ProvisionReconciler) status(ctx context.Context, before, p *api.Provision, res provision.Result, loopErr error) (ctrl.Result, error) {
	p.Status.ObservedGeneration = p.Generation
	p.Status.Inventory, p.Status.Pending = res.Inventory, res.Pending
	recorded := r.addressChanged(ctx, p, res.AddressChanged)
	p.Status.Replicas, p.Status.ReadyReplicas = 0, 0
	for _, m := range p.Status.Members {
		if m.State == api.MemberRemoving {
			continue
		}
		p.Status.Replicas++
		if m.State == api.MemberRunning {
			p.Status.ReadyReplicas++
		}
	}
	cond := provisionReady(p, res, loopErr)
	cond.ObservedGeneration = p.Generation
	meta.SetStatusCondition(&p.Status.Conditions, cond)
	for _, name := range res.Gone {
		r.Recorder.Eventf(p, nil, corev1.EventTypeNormal, "MachineGone", "Replace", "Machine %s was deleted; the Provision replaces its member", name)
	}
	after := r.Resync
	// A removed member is dropped in a later pass, once its objects are gone.
	if cond.Status != metav1.ConditionTrue || recorded || slices.ContainsFunc(p.Status.Members, func(m api.ProvisionMember) bool { return m.State == api.MemberRemoving }) {
		after = r.Poll
	}
	return ctrl.Result{RequeueAfter: after}, patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status)
}
