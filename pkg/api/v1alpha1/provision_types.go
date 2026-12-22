package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fleetv1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

const (
	// LabelProvision is the label with the name of the Provision that an object was created for.
	// The controller sets it on every object it applies for a Provision.
	LabelProvision = "fleet.chalkos.dev/provision"
	// AnnotationReplace asks the controller to replace a machine. Users set it on a Machine that a
	// Provision created. The value is the reason, or "true" if there is none.
	AnnotationReplace = "fleet.chalkos.dev/replace"
	// AnnotationReplaceRequested is the same request as AnnotationReplace, but rendered by a
	// class's graph from the state of its infrastructure. Empty or absent means no request.
	//
	// If the request disappears before the replacement member exists, the replacement is cancelled.
	// After that it always completes, because infrastructure such as a restarted VM may lose the
	// signal the request was rendered from.
	AnnotationReplaceRequested = "fleet.chalkos.dev/replace-requested"
	// AnnotationDisrupt asks the controller to prepare a node for an interruption after which the
	// same node comes back. Users set it on an installed Machine. The value is the reason.
	AnnotationDisrupt = "fleet.chalkos.dev/disrupt"
	// AnnotationDisruptRequested is the same request as AnnotationDisrupt, but rendered by a
	// class's graph.
	AnnotationDisruptRequested = "fleet.chalkos.dev/disrupt-requested"

	// ConditionReplacement is True on a Machine while its replacement is requested or in progress.
	ConditionReplacement = "Replacement"
	// ConditionDisruption is the handshake between a Machine and its infrastructure about an
	// interruption.
	ConditionDisruption = "Disruption"
	// ConditionJoined tells whether the node has joined its flavor's cluster.
	ConditionJoined = "Joined"

	// ConditionPermitted tells whether the controller has permission to create and read every
	// object in a ProvisionClass.
	ConditionPermitted = "Permitted"
)

// Reasons of a Machine's Replacement condition.
const (
	// ReplacementRequested: a replacement is requested but has not started, because another member
	// of the pool is being replaced or the Provision is paused.
	ReplacementRequested = "Requested"
	// ReplacementSurging: the replacement member has been created and is joining.
	ReplacementSurging = "Surging"
	// ReplacementRemoving: the replacement has joined, and the old member is being removed.
	ReplacementRemoving = "Removing"
	// ReplacementNotProvisioned: the request is ignored, because no Provision created the Machine.
	ReplacementNotProvisioned = "NotProvisioned"
)

// ProvisionClassSpec defines the values a Provision may set and the resource graph the controller
// renders for each Provision.
type ProvisionClassSpec struct {
	// Schema defines the values a Provision may set, in KRO's SimpleSchema. It maps a field name to
	// a type with markers, such as "integer | default=2 minimum=1", or to an object of such fields.
	// The key chalkos is reserved: the controller passes the cluster, the pool and the members to
	// the graph under schema.spec.chalkos.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Schema *apiextensionsv1.JSON `json:"schema,omitempty"`
	// Types defines custom SimpleSchema types for use in the schema, such as {"Port": {"name":
	// "string", "port": "integer"}}. Names starting with chalkos are reserved.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Types *apiextensionsv1.JSON `json:"types,omitempty"`
	// Resources is the graph. It has the objects the class creates, as templates with ${} CEL
	// expressions, and the objects it only reads, as externalRefs. All objects are in the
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
	// ID is the resource's name in the graph's expressions, for example vms in ${vms.status}.
	// +kubebuilder:validation:Pattern=`^[a-z][a-zA-Z0-9]*$`
	ID string `json:"id"`
	// Template is an object the class creates. It must not set a namespace, because the controller
	// creates it in the Provision's namespace.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Template *apiextensionsv1.JSON `json:"template,omitempty"`
	// ExternalRef reads objects in the Provision's namespace that the class does not create.
	// +optional
	ExternalRef *ExternalRef `json:"externalRef,omitempty"`
	// ReadyWhen is a list of CEL expressions, each written as ${…}. Resources that read this one
	// are only rendered once all of them are true.
	// +optional
	ReadyWhen []string `json:"readyWhen,omitempty"`
	// IncludeWhen is a list of CEL expressions, each written as ${…}. The resource is only
	// created if all of them are true, and it is removed when that changes.
	// +optional
	IncludeWhen []string `json:"includeWhen,omitempty"`
	// ForEach creates one object per element of a list. Each entry binds one variable to a ${…}
	// expression that returns a list. Several entries are combined into their cartesian product.
	// +kubebuilder:validation:items:MinProperties=1
	// +kubebuilder:validation:items:MaxProperties=1
	// +optional
	ForEach []map[string]string `json:"forEach,omitempty"`
}

// ExternalRef reads objects in the Provision's namespace that the graph does not create. It refers
// to one object by name, or to all objects that match a label selector. The graph sees the latter
// as a list.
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

// ExternalRefMetadata selects objects by name or by label. Its values may contain ${} expressions.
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
	// ObservedGeneration is the generation of the spec that this status belongs to.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Outputs lists the fleet.chalkos.dev kinds the graph creates, such as Machine and Endpoint,
	// sorted by name.
	// +optional
	Outputs []string `json:"outputs,omitempty"`
	// Conditions has two entries. Ready tells whether the graph compiles and follows the
	// controller's rules. Permitted tells whether the controller has permission to create and read
	// every object in it.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// ProvisionClass describes how something is provisioned. It defines the values a Provision may set,
// with defaults, and a resource graph in KRO's format. The graph creates the infrastructure and the
// Machines and Endpoints that represent it. ProvisionClasses are written by a platform admin.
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
	// PoolRef names the MachinePool the Machines join. The pool also determines the cluster.
	// +optional
	PoolRef *fleetv1.LocalRef `json:"poolRef,omitempty"`
	// ClusterRef names the Cluster of a Provision whose class creates no Machines, such as a load
	// balancer.
	// +optional
	ClusterRef *fleetv1.LocalRef `json:"clusterRef,omitempty"`
	// Replicas is the number of members the Provision keeps. kubectl scale sets it. It is required
	// with a poolRef and not allowed with a clusterRef.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
	// Values sets the class's values for this Provision. Values that are left out use the class's
	// defaults.
	// +kubebuilder:validation:Type=object
	// +kubebuilder:pruning:PreserveUnknownFields
	// +optional
	Values *apiextensionsv1.JSON `json:"values,omitempty"`
	// Paused stops the controller from changing the Provision's members and objects.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// MemberState is the state of a member of a Provision.
// +kubebuilder:validation:Enum=Pending;Joining;Running;Removing
type MemberState string

// The states of a member.
const (
	// MemberPending: its Machine does not exist yet.
	MemberPending MemberState = "Pending"
	// MemberJoining: its Machine exists but is not running yet.
	MemberJoining MemberState = "Joining"
	// MemberRunning: its Machine's phase is Running.
	MemberRunning MemberState = "Running"
	// MemberRemoving: the member is not in the graph any more. Its Machine is removed first, then
	// its other objects.
	MemberRemoving MemberState = "Removing"
)

// ProvisionMember is a member of a Provision. The class's graph renders one Machine for it.
type ProvisionMember struct {
	// Name is the name of the member and of its Machine. It is never reused.
	Name string `json:"name"`
	// State is the current state of the member.
	State MemberState `json:"state"`
	// Replaces is the name of the member that this one replaces. The old member is removed once
	// this one has joined.
	// +optional
	Replaces string `json:"replaces,omitempty"`
	// ReplaceReason is why the member is replaced. The controller sets it when it adds the
	// replacement member, or when the class renders a different address for an installed node. From
	// then on the replacement completes even if the request is withdrawn.
	// +optional
	ReplaceReason string `json:"replaceReason,omitempty"`
}

// ProvisionObject is an object created by the Provision's graph, as the controller last applied it.
type ProvisionObject struct {
	// APIVersion is the version through which the controller last applied the object. It does not
	// identify the object, only group, kind and name do. A class can therefore switch to another
	// served version of the kind and keep the object.
	APIVersion string `json:"apiVersion"`
	// Kind of the object.
	Kind string `json:"kind"`
	// Name of the object, in the Provision's namespace.
	Name string `json:"name"`
	// UID is the object's uid from when the controller applied it. The controller only applies and
	// deletes the object with this uid. If an object with the same name has another uid, it
	// replaced the Provision's object and the controller does not touch it.
	// +optional
	UID types.UID `json:"uid,omitempty"`
	// Node is the id of the class resource that rendered the object.
	Node string `json:"node"`
	// Wave is the resource's layer in the graph. Objects are removed from the highest wave to the
	// lowest.
	Wave int32 `json:"wave"`
	// Hash is the SHA-256 of the object as the controller last applied it.
	// +optional
	Hash string `json:"hash,omitempty"`
	// Generation is the object's generation after the controller applied it. If the object has
	// another one, someone changed it and the controller applies it again.
	// +optional
	Generation int64 `json:"generation,omitempty"`
	// Removing is set when the object is not in the graph any more and the controller is removing
	// it.
	// +optional
	Removing bool `json:"removing,omitempty"`
}

// ProvisionStatus is a Provision's status.
type ProvisionStatus struct {
	// ObservedGeneration is the generation of the spec that this status belongs to.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Replicas is the number of members, without those being removed. kubectl scale reads it.
	// +optional
	Replicas int32 `json:"replicas,omitempty"`
	// ReadyReplicas is the number of members in the state Running.
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
	// Members lists the Provision's members, oldest first.
	// +listType=map
	// +listMapKey=name
	// +optional
	Members []ProvisionMember `json:"members,omitempty"`
	// Inventory lists the objects created by the graph. The controller uses it to remove objects
	// without evaluating the graph.
	// +optional
	Inventory []ProvisionObject `json:"inventory,omitempty"`
	// Pending lists the class resources that could not be rendered in the last evaluation, because
	// a value they read is not available yet. Their existing objects are not changed.
	// +optional
	Pending []string `json:"pending,omitempty"`
	// Conditions are the Provision's conditions, such as Ready.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Provision uses a ProvisionClass to create something: members of a MachinePool, for example
// virtual machines, or objects for a Cluster, for example a load balancer and its Endpoint.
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
