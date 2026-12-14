package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fleetv1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

const (
	// LabelProvision names the Provision whose graph made an object. The controller sets it on
	// every object it applies for a Provision.
	LabelProvision = "fleet.chalkos.dev/provision"
	// AnnotationReplace, set by a user on a Machine a Provision made, asks the controller to
	// replace the machine; the value is the reason, "true" when none is given.
	AnnotationReplace = "fleet.chalkos.dev/replace"
	// AnnotationReplaceRequested is AnnotationReplace as a class's graph renders it from its
	// infrastructure's state; empty or absent is no request. A request that clears before its
	// replacement member exists cancels the replacement; once that member exists, the
	// replacement completes whether the request stands or not, since infrastructure such as a
	// restarted VM may drop the signal it rendered the request from.
	AnnotationReplaceRequested = "fleet.chalkos.dev/replace-requested"
	// AnnotationDisrupt, set by a user on an installed Machine, asks the controller to hold the
	// node for an interruption in place; the value is the reason.
	AnnotationDisrupt = "fleet.chalkos.dev/disrupt"
	// AnnotationDisruptRequested is AnnotationDisrupt as a class's graph renders it.
	AnnotationDisruptRequested = "fleet.chalkos.dev/disrupt-requested"

	// ConditionReplacement is a Machine's replacement: True while it is requested or runs.
	ConditionReplacement = "Replacement"
	// ConditionDisruption is a Machine's disruption handshake with its infrastructure.
	ConditionDisruption = "Disruption"
	// ConditionJoined is whether the node joined its flavor's cluster.
	ConditionJoined = "Joined"

	// ConditionPermitted is whether the controller may make and read every object a
	// ProvisionClass names.
	ConditionPermitted = "Permitted"
)

// Reasons of a Machine's Replacement condition.
const (
	// ReplacementRequested: a request stands, and the replacement has not started, because
	// another member of the pool is being replaced or the Provision is paused.
	ReplacementRequested = "Requested"
	// ReplacementSurging: the replacement member joins.
	ReplacementSurging = "Surging"
	// ReplacementRemoving: the replacement joined; the member is removed.
	ReplacementRemoving = "Removing"
	// ReplacementNotProvisioned: a replace request on a Machine no Provision made; nothing
	// happens.
	ReplacementNotProvisioned = "NotProvisioned"
)

// ProvisionClassSpec is a ProvisionClass's spec: the values a Provision may set and the resource
// graph the controller renders for each Provision.
type ProvisionClassSpec struct {
	// Schema are the values a Provision may set, in KRO's SimpleSchema: a field name to a type and
	// its markers, such as "integer | default=2 minimum=1", or to an object of such fields. The key
	// chalkos is reserved: under schema.spec.chalkos the graph reads what the controller passes
	// down, the cluster, the pool and the members.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Schema *apiextensionsv1.JSON `json:"schema,omitempty"`
	// Types are custom SimpleSchema types the schema names, such as
	// {"Port": {"name": "string", "port": "integer"}}. Names starting with chalkos are reserved.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Types *apiextensionsv1.JSON `json:"types,omitempty"`
	// Resources are the graph: the objects the class makes, as templates with ${} CEL
	// expressions, and the objects it reads, as externalRefs. Every object is in the
	// Provision's namespace.
	// +kubebuilder:validation:MinItems=1
	// +listType=map
	// +listMapKey=id
	Resources []ProvisionResource `json:"resources"`
}

// ProvisionResource is a resource of a class's graph, in KRO's resource format.
// +kubebuilder:validation:XValidation:rule="has(self.template) != has(self.externalRef)",message="a resource has exactly one of template and externalRef"
// +kubebuilder:validation:XValidation:rule="!has(self.externalRef) || !has(self.forEach)",message="an externalRef takes no forEach"
type ProvisionResource struct {
	// ID names the resource in the graph's expressions, as ${vms.status}.
	// +kubebuilder:validation:Pattern=`^[a-z][a-zA-Z0-9]*$`
	ID string `json:"id"`
	// Template is an object the class makes. It names no namespace: the controller puts it in
	// the Provision's.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Template *apiextensionsv1.JSON `json:"template,omitempty"`
	// ExternalRef reads objects the class does not make, in the Provision's namespace.
	// +optional
	ExternalRef *ExternalRef `json:"externalRef,omitempty"`
	// ReadyWhen are CEL expressions, each ${…}, that must all be true before the resources that
	// read this one are rendered.
	// +optional
	ReadyWhen []string `json:"readyWhen,omitempty"`
	// IncludeWhen are CEL expressions, each ${…}, that must all be true for the resource to be
	// made; a resource that stops being included is removed.
	// +optional
	IncludeWhen []string `json:"includeWhen,omitempty"`
	// ForEach makes one object per element: each entry binds one variable to a ${…} expression
	// of a list, and several entries make their cartesian product.
	// +kubebuilder:validation:items:MinProperties=1
	// +kubebuilder:validation:items:MaxProperties=1
	// +optional
	ForEach []map[string]string `json:"forEach,omitempty"`
}

// ExternalRef reads objects a graph does not make, in the Provision's namespace: one by its name,
// or every object a label selector matches, which the graph reads as a list.
// +kubebuilder:validation:XValidation:rule="has(self.metadata.name) != has(self.metadata.selector)",message="an externalRef names exactly one of metadata.name and metadata.selector"
type ExternalRef struct {
	// APIVersion of the objects, such as v1.
	// +kubebuilder:validation:MinLength=1
	APIVersion string `json:"apiVersion"`
	// Kind of the objects, such as Pod.
	// +kubebuilder:validation:MinLength=1
	Kind string `json:"kind"`
	// Metadata names the object or selects the objects.
	Metadata ExternalRefMetadata `json:"metadata"`
}

// ExternalRefMetadata names an object or selects objects. Its values may hold ${} expressions.
type ExternalRefMetadata struct {
	// Name of the object.
	// +optional
	Name string `json:"name,omitempty"`
	// Selector selects objects by their labels.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`
}

// ProvisionClassStatus is a ProvisionClass's status.
type ProvisionClassStatus struct {
	// ObservedGeneration is the generation of the spec the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Outputs are the kinds of fleet.chalkos.dev the graph makes, such as Machine and Endpoint,
	// in name order.
	// +optional
	Outputs []string `json:"outputs,omitempty"`
	// Conditions are Ready, whether the graph compiles and keeps the controller's rules, and
	// Permitted, whether the controller may make and read every object it names.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ProvisionClass says how something is provisioned: the values a Provision may set, with
// defaults, and a resource graph in KRO's format that makes the infrastructure and the Machines
// and Endpoints that stand for it. A platform admin writes it.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories=chalkos
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Permitted",type=string,JSONPath=`.status.conditions[?(@.type=="Permitted")].status`
// +kubebuilder:printcolumn:name="Outputs",type=string,JSONPath=`.status.outputs`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type ProvisionClass struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   ProvisionClassSpec   `json:"spec"`
	Status ProvisionClassStatus `json:"status,omitempty"`
}

// ProvisionClassList is a list of ProvisionClasses.
//
// +kubebuilder:object:root=true
type ProvisionClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProvisionClass `json:"items"`
}

// ProvisionSpec is a Provision's spec.
// +kubebuilder:validation:XValidation:rule="has(self.poolRef) != has(self.clusterRef)",message="a Provision names exactly one of poolRef and clusterRef"
// +kubebuilder:validation:XValidation:rule="has(self.poolRef) || !has(self.replicas)",message="replicas needs a poolRef: a Provision of a cluster makes no Machines"
// +kubebuilder:validation:XValidation:rule="!has(self.poolRef) || has(self.replicas)",message="a Provision of a pool needs replicas, which /scale reads"
// +kubebuilder:validation:XValidation:rule="has(self.poolRef) == has(oldSelf.poolRef) && (!has(self.poolRef) || self.poolRef == oldSelf.poolRef) && (!has(self.clusterRef) || self.clusterRef == oldSelf.clusterRef)",message="poolRef and clusterRef are immutable"
type ProvisionSpec struct {
	// ClassRef names the ProvisionClass.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="classRef is immutable"
	ClassRef fleetv1.LocalRef `json:"classRef"`
	// PoolRef names the MachinePool the Machines join; it gives the cluster too.
	// +optional
	PoolRef *fleetv1.LocalRef `json:"poolRef,omitempty"`
	// ClusterRef names the Cluster of a Provision whose class makes no Machines, such as a load
	// balancer's.
	// +optional
	ClusterRef *fleetv1.LocalRef `json:"clusterRef,omitempty"`
	// Replicas is how many members the Provision keeps; kubectl scale sets it. A Provision of a
	// pool needs it, and one of a cluster has none.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
	// Values are the class's values for this Provision; the class's defaults fill in the rest.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Values *apiextensionsv1.JSON `json:"values,omitempty"`
	// Paused stops the controller from changing the Provision's members and objects.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// MemberState is where a member of a Provision is.
// +kubebuilder:validation:Enum=Pending;Joining;Running;Removing
type MemberState string

// The states of a member.
const (
	// MemberPending: its Machine does not exist yet.
	MemberPending MemberState = "Pending"
	// MemberJoining: its Machine exists and does not run yet.
	MemberJoining MemberState = "Joining"
	// MemberRunning: its Machine's phase is Running.
	MemberRunning MemberState = "Running"
	// MemberRemoving: the member left the graph; its Machine is removed, then its other objects.
	MemberRemoving MemberState = "Removing"
)

// ProvisionMember is a member of a Provision: a machine name the class's graph renders.
type ProvisionMember struct {
	// Name is the member's name, which its Machine takes. It is never reused.
	Name string `json:"name"`
	// State is where the member is.
	State MemberState `json:"state"`
	// Replaces names the member this one replaces, which is removed once this one joined.
	// +optional
	Replaces string `json:"replaces,omitempty"`
	// ReplaceReason is why the member is replaced. The controller records it once the member's
	// replacement surges, or when the class renders another address for its installed node; from
	// then on the replacement goes on, whether the request stands or not.
	// +optional
	ReplaceReason string `json:"replaceReason,omitempty"`
}

// ProvisionObject is an object the Provision's graph made, as the controller last applied it.
type ProvisionObject struct {
	// APIVersion is the version the controller last applied the object through. The object's
	// group, kind and name identify it: a class that moves it to another served version of its
	// kind names the same object.
	APIVersion string `json:"apiVersion"`
	// Kind of the object.
	Kind string `json:"kind"`
	// Name of the object, in the Provision's namespace.
	Name string `json:"name"`
	// UID is the object's uid, as the API server returned it when the controller applied the
	// object. The controller applies and deletes only the object of this uid; an object of the
	// name with another uid replaced the Provision's, and the controller leaves it alone.
	// +optional
	UID types.UID `json:"uid,omitempty"`
	// Node is the id of the class resource that rendered the object.
	Node string `json:"node"`
	// Wave is the resource's layer in the graph; removal goes from the highest wave down.
	Wave int32 `json:"wave"`
	// Hash is the SHA-256 of the object as the controller last applied it.
	// +optional
	Hash string `json:"hash,omitempty"`
	// Generation is the object's generation after the controller applied it; another one means
	// someone changed it, and the controller applies it again.
	// +optional
	Generation int64 `json:"generation,omitempty"`
	// Removing is set once the object left the graph and the controller removes it.
	// +optional
	Removing bool `json:"removing,omitempty"`
}

// ProvisionStatus is a Provision's status.
type ProvisionStatus struct {
	// ObservedGeneration is the generation of the spec the status describes.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Replicas is how many members are not being removed; kubectl scale reads it.
	// +optional
	Replicas int32 `json:"replicas,omitempty"`
	// ReadyReplicas is how many members are Running.
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
	// Members are the Provision's members, oldest first.
	// +listType=map
	// +listMapKey=name
	// +optional
	Members []ProvisionMember `json:"members,omitempty"`
	// Inventory are the objects the graph made, which removal and deletion work from without
	// evaluating the graph.
	// +optional
	Inventory []ProvisionObject `json:"inventory,omitempty"`
	// Pending are the class resources the last evaluation could not render yet, because a value
	// they read is not there yet; their objects stay as they are.
	// +optional
	Pending []string `json:"pending,omitempty"`
	// Conditions are the Provision's conditions, such as Ready.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Provision asks a ProvisionClass for something: members of a MachinePool, as virtual
// machines, or objects of a Cluster, as a load balancer and its Endpoint.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas
// +kubebuilder:resource:categories=chalkos
// +kubebuilder:printcolumn:name="Class",type=string,JSONPath=`.spec.classRef.name`
// +kubebuilder:printcolumn:name="Pool",type=string,JSONPath=`.spec.poolRef.name`
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.clusterRef.name`,priority=1
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=`.spec.replicas`
// +kubebuilder:printcolumn:name="Running",type=integer,JSONPath=`.status.readyReplicas`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Provision struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   ProvisionSpec   `json:"spec"`
	Status ProvisionStatus `json:"status,omitempty"`
}

// ProvisionList is a list of Provisions.
//
// +kubebuilder:object:root=true
type ProvisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Provision `json:"items"`
}
