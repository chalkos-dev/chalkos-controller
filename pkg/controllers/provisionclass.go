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
	// ReasonCompiled: the class's graph compiles and follows the controller's rules.
	ReasonCompiled = "Compiled"
	// ReasonCompileFailed: the graph does not compile or breaks a rule.
	ReasonCompileFailed = "CompileFailed"
	// ReasonKindNotServed: the API server does not serve one of the class's kinds yet, because its
	// CRD is not installed or its schema is not published yet.
	ReasonKindNotServed = "KindNotServed"
	// ReasonPermitted: the controller has permission to create and read all of the class's objects.
	ReasonPermitted = "Permitted"
	// ReasonNotPermitted: the controller lacks permissions for some of the class's resources.
	ReasonNotPermitted = "NotPermitted"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisionclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisionclasses/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=authorization.k8s.io,resources=selfsubjectaccessreviews,verbs=create

// ProvisionClassReconciler compiles each class and checks whether the controller has permission to
// create and read all of its objects.
type ProvisionClassReconciler struct {
	Client client.Client
	Engine *provision.Engine
	// Retry is how soon a class is checked again if it does not compile or the controller lacks
	// permissions. The missing CRD or ClusterRole may be created later.
	Retry time.Duration
}

func (r *ProvisionClassReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).Named("provisionclass").For(&api.ProvisionClass{}, specChanged).Complete(r)
}

// verbs returns the permissions the controller needs on a resource. It applies, reads and deletes
// the objects of a template, and reads and watches those of an externalRef.
func verbs(template bool) []string {
	if template {
		return []string{"get", "create", "patch", "update", "delete"}
	}
	return []string{"get", "list", "watch"}
}

// notServed reports whether err means that the API server does not serve a kind or its schema yet.
// The class will compile once it does.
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

// missing returns the permissions that the controller lacks for the class's resources, as "<verb>
// <group>/<resource>". The empty group is written as core.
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
