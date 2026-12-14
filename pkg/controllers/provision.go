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

// FinalizerProvision holds a deleted Provision until every object its graph made is gone.
const FinalizerProvision = "fleet.chalkos.dev/provision"

// Reasons of a Provision's Ready condition, besides ReasonRemoving: objects that left the graph,
// or of a deleted Provision, are being removed.
const (
	// ReasonClassNotReady: the Provision's class is missing, or its Ready condition is not True
	// for its current spec.
	ReasonClassNotReady = "ClassNotReady"
	// ReasonNoPool: the pool the Provision names does not exist.
	ReasonNoPool = "NoPool"
	// ReasonValuesInvalid: the Provision's values do not keep the class's schema.
	ReasonValuesInvalid = "ValuesInvalid"
	// ReasonGraphFailed: the graph could not be rendered, or an object not be applied or removed.
	ReasonGraphFailed = "GraphFailed"
	// ReasonConflict: objects of the names the graph renders, or of entries being removed, exist
	// and are not the Provision's: it did not make them, or they replaced the objects it made.
	// Removal waits on them.
	ReasonConflict = "Conflict"
	// ReasonPending: resources of the graph wait for data or for readiness.
	ReasonPending = "Pending"
	// ReasonReplacing: a member is being replaced; its replacement has not joined yet.
	ReasonReplacing = "Replacing"
	// ReasonJoining: members' Machines do not run yet.
	ReasonJoining = "Joining"
	// ReasonProvisioned: every object of the graph is applied, and every member runs.
	ReasonProvisioned = "Provisioned"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions/finalizers,verbs=update
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=endpoints,verbs=get;list;watch;create;update;patch;delete

// ProvisionReconciler keeps a Provision's members and the objects its class's graph renders, and
// removes them once the Provision is deleted.
type ProvisionReconciler struct {
	Client client.Client
	// Reader reads the objects a class names past the manager's cache, which holds only the
	// metadata of an externalRef's kind, for its watch.
	Reader client.Reader
	// Discovery tells which versions the API server serves now, for removal.
	Discovery discovery.DiscoveryInterface
	Recorder  events.EventRecorder
	Engine    *provision.Engine
	// Poll is how soon a Provision is evaluated again while anything is pending, not ready or
	// being removed; Resync otherwise. A change of an object its class reads through an
	// externalRef evaluates it at once.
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

// byProvisionLabel maps an object to the Provision its label names.
func byProvisionLabel(_ context.Context, o client.Object) []reconcile.Request {
	if name := o.GetLabels()[api.LabelProvision]; name != "" {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	}
	return nil
}

// ofClass maps a class to the Provisions of every namespace that name it. It runs on a change of
// the class's status too, since a Provision waits for its class's Ready condition.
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
	var p api.Provision
	if err := r.Client.Get(ctx, req.NamespacedName, &p); err != nil {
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
	// The resync stays the backstop for a kind whose watch could not start.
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
		// The next members are recorded before anything is made of them, so no later reconcile
		// picks another name for the same replica.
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

// members records the next step of the Provision's members in its status.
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
	// A removed member's objects are gone once its Machine is gone and no object of the
	// inventory is still being removed.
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
		if err := patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status); err != nil {
			return err
		}
		r.replaceEvents(p, before.Status.Members, next)
	}
	return r.replacements(ctx, p, l.Items)
}

// replaceEvents records a Surge event for each member that surged from have to next, and a
// Replaced event for each member that went Removing once its replacement joined.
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

// replacements writes each member Machine's Replacement condition, where it changed, and records
// ReplaceRequested on a Machine whose request is new. The condition is absent on a Machine with no
// request whose replacement has not started.
func (r *ProvisionReconciler) replacements(ctx context.Context, p *api.Provision, machines []v1.Machine) error {
	members := map[string]api.ProvisionMember{}
	for _, m := range p.Status.Members {
		members[m.Name] = m
	}
	// The member whose surge is live, which the other flagged members wait for.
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

// surgeFor is the member that replaces name and is not being removed, nil for none.
func surgeFor(members []api.ProvisionMember, name string) *api.ProvisionMember {
	i := slices.IndexFunc(members, func(m api.ProvisionMember) bool { return m.Replaces == name && m.State != api.MemberRemoving })
	if i < 0 {
		return nil
	}
	return &members[i]
}

// reasonOf is the ReplaceReason of the member of the name.
func reasonOf(members []api.ProvisionMember, name string) string {
	if i := slices.IndexFunc(members, func(m api.ProvisionMember) bool { return m.Name == name }); i >= 0 {
		return members[i].ReplaceReason
	}
	return ""
}

// replaceSource names where the Machine's replace request comes from.
func replaceSource(m *v1.Machine) string {
	if m.Annotations[api.AnnotationReplace] != "" {
		return "requested with " + api.AnnotationReplace
	}
	if m.Annotations[api.AnnotationReplaceRequested] != "" {
		return "requested by the class with " + api.AnnotationReplaceRequested
	}
	return "recorded by the controller"
}

// replaceReason is the reason of the Machine's replace request: the user's annotation first,
// then the class's; "true" reads as requested with the annotation.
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

// deleted removes every object of a deleted Provision, then lets it go.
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
		// The finalizer stays: the inventory keeps the entries of the objects removal waits on.
		cond = conflictCondition(res)
	}
	cond.ObservedGeneration = p.Generation
	meta.SetStatusCondition(&p.Status.Conditions, cond)
	// The inventory is saved even when the removal failed, so the next pass knows what is left.
	if perr := patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status); perr != nil || err != nil {
		return ctrl.Result{}, errors.Join(err, perr)
	}
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

// notReady records why the Provision cannot be evaluated and tries again after Poll.
func (r *ProvisionReconciler) notReady(ctx context.Context, before, p *api.Provision, reason, msg string) (ctrl.Result, error) {
	p.Status.ObservedGeneration = p.Generation
	cond := readyCondition(metav1.ConditionFalse, reason, msg)
	cond.ObservedGeneration = p.Generation
	meta.SetStatusCondition(&p.Status.Conditions, cond)
	return ctrl.Result{RequeueAfter: r.Poll}, patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status)
}

// removingMessage says how many objects are being removed and why any of them stay.
func removingMessage(res provision.Result) string {
	msg := fmt.Sprintf("removing %d objects", res.Removing)
	if len(res.Held) > 0 {
		msg += "; " + strings.Join(res.Held, "; ")
	}
	return msg
}

// conflictCondition is the Ready condition that names the objects the loop leaves alone.
func conflictCondition(res provision.Result) metav1.Condition {
	return readyCondition(metav1.ConditionFalse, ReasonConflict,
		"objects of these names exist and are not the Provision's: "+strings.Join(res.Conflicts, ", "))
}

// provisionReady is the Ready condition after a pass of the loop, from the most to the least urgent
// thing to say.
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

// replacing says which member is being replaced, why, and how its surge stands; "" when none is.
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

// addressChanged records the reason of each member whose installed Machine the class renders at
// another address, which the next pass of Members replaces, and the AddressChanged event on the
// Machine. A member that is already being replaced or removed keeps its reason. It reports
// whether it recorded any.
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

// status records a pass of the loop, even one that failed, and decides when the next one runs.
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
	// A removed member is dropped on a later pass, once its objects are gone.
	if cond.Status != metav1.ConditionTrue || recorded || slices.ContainsFunc(p.Status.Members, func(m api.ProvisionMember) bool { return m.State == api.MemberRemoving }) {
		after = r.Poll
	}
	return ctrl.Result{RequeueAfter: after}, patchStatus(ctx, r.Client, p, client.MergeFrom(before), before.Status, p.Status)
}
