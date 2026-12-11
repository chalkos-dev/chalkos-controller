package controllers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/cel/openapi/resolver"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Reasons of a ProvisionClass's conditions.
const (
	// ReasonCompiled: the class's graph compiles and keeps the controller's rules.
	ReasonCompiled = "Compiled"
	// ReasonCompileFailed: the graph does not compile or breaks a rule.
	ReasonCompileFailed = "CompileFailed"
	// ReasonKindNotServed: the API server does not serve a kind the class names yet, as before
	// its CRD is installed or while the API server publishes its schema.
	ReasonKindNotServed = "KindNotServed"
	// ReasonPermitted: the controller may make and read every object the class names.
	ReasonPermitted = "Permitted"
	// ReasonNotPermitted: the controller lacks verbs on some of the class's resources.
	ReasonNotPermitted = "NotPermitted"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisionclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisionclasses/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=authorization.k8s.io,resources=selfsubjectaccessreviews,verbs=create

// ProvisionClassReconciler compiles each class and says whether the controller may make and read
// every object it names.
type ProvisionClassReconciler struct {
	Client client.Client
	Engine *provision.Engine
	// Retry is how soon a class that does not compile, or names objects the controller may not
	// make, is checked again: a CRD or a ClusterRole it needs may come later.
	Retry time.Duration
}

func (r *ProvisionClassReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("provisionclass").For(&api.ProvisionClass{}, specChanged).Complete(r)
}

// verbs are what the controller does with a resource's objects: it applies, reads and deletes a
// template's, and reads and watches a ref's.
func verbs(template bool) []string {
	if template {
		return []string{"get", "create", "patch", "update", "delete"}
	}
	return []string{"get", "list", "watch"}
}

// notServed reports whether err says that the API server does not serve a kind, or its schema,
// yet: a class naming it compiles once it does.
func notServed(err error) bool {
	return errors.Is(err, resolver.ErrSchemaNotFound) || meta.IsNoMatchError(err)
}

func (r *ProvisionClassReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var class api.ProvisionClass
	if err := r.Client.Get(ctx, req.NamespacedName, &class); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	before := class.DeepCopy()
	class.Status.ObservedGeneration = class.Generation
	set := func(typ string, status metav1.ConditionStatus, reason, msg string) {
		meta.SetStatusCondition(&class.Status.Conditions, metav1.Condition{Type: typ, Status: status, Reason: reason,
			Message: msg, ObservedGeneration: class.Generation})
	}
	var result ctrl.Result
	checked, err := r.Engine.Check(&class)
	if err != nil {
		reason := ReasonCompileFailed
		if notServed(err) {
			reason = ReasonKindNotServed
		}
		set(v1.ConditionReady, metav1.ConditionFalse, reason, err.Error())
		meta.RemoveStatusCondition(&class.Status.Conditions, api.ConditionPermitted)
		class.Status.Outputs = nil
		result.RequeueAfter = r.Retry
	} else {
		set(v1.ConditionReady, metav1.ConditionTrue, ReasonCompiled, "the graph compiles")
		class.Status.Outputs = checked.Outputs
		missing, err := r.missing(ctx, checked)
		if err != nil {
			return ctrl.Result{}, err
		}
		if len(missing) > 0 {
			set(api.ConditionPermitted, metav1.ConditionFalse, ReasonNotPermitted, "missing: "+strings.Join(missing, ", ")+
				" (grant them with a ClusterRole labelled fleet.chalkos.dev/aggregate-to-controller=true)")
			result.RequeueAfter = r.Retry
		} else {
			set(api.ConditionPermitted, metav1.ConditionTrue, ReasonPermitted, "the controller may make and read every object the class names")
		}
	}
	return result, patchStatus(ctx, r.Client, &class, client.MergeFrom(before), before.Status, class.Status)
}

// missing are the verbs the controller lacks on the class's resources, as "<verb> <group>/<resource>",
// with core for the empty group.
func (r *ProvisionClassReconciler) missing(ctx context.Context, c provision.Checked) ([]string, error) {
	var out []string
	for _, n := range c.Nodes {
		for _, verb := range verbs(n.Template) {
			review := &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authorizationv1.ResourceAttributes{Group: n.GVR.Group, Resource: n.GVR.Resource, Verb: verb}}}
			if err := r.Client.Create(ctx, review); err != nil {
				return nil, err
			}
			if review.Status.Allowed {
				continue
			}
			group := n.GVR.Group
			if group == "" {
				group = "core"
			}
			if s := fmt.Sprintf("%s %s/%s", verb, group, n.GVR.Resource); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}
