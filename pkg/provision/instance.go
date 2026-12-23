// The comments // --8<-- mark the section the docs include.

package provision

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kubernetes-sigs/kro/pkg/simpleschema"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// --8<-- [start:chalkos]

// Chalkos is what the controller passes to a class in schema.spec.chalkos.
type Chalkos struct {
	// Cluster is the Provision's cluster.
	Cluster string `json:"cluster"`
	// Pool is the pool the members join. It is empty for a Provision that belongs to a cluster.
	Pool string `json:"pool"`
	// Members are the members the graph renders: all members that are not being removed.
	Members []Member `json:"members"`
}

// --8<-- [end:chalkos]

// Instance returns the Provision as the class's graph sees it under schema. It has the Provision's
// name and namespace. Its spec has the class's defaults overlaid with the Provision's values, plus
// chalkos. The values are checked against the class's schema.
//
// KRO normally leaves defaulting and validation to the CRD it generates. A class has no CRD, so
// Instance runs the API server's code for both.
func Instance(class *api.ProvisionClass, p *api.Provision, c Chalkos) (*unstructured.Unstructured, error) {
	spec, types, err := classSchema(class)
	if err != nil {
		return nil, err
	}
	values, err := decodeObject(p.Spec.Values)
	if err != nil {
		return nil, fmt.Errorf("values: %w", err)
	}
	if _, ok := values[reserved]; ok {
		return nil, fmt.Errorf("values.%s is reserved for what the controller passes down", reserved)
	}
	props, err := simpleschema.ToOpenAPISpec(spec, types)
	if err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	// ToOpenAPISpec returns maps with Allows false in additionalProperties, which forbids every
	// key. Decoding the schema from JSON sets Allows, as it does when the API server reads a CRD.
	raw, err := json.Marshal(props)
	if err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	props = &apiextensionsv1.JSONSchemaProps{}
	if err := json.Unmarshal(raw, props); err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	var internal apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(props, &internal, nil); err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	s, err := structuralschema.NewStructural(&internal)
	if err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	opts := structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}
	if unknown := pruning.PruneWithOptions(values, s, false, opts); len(unknown) > 0 {
		return nil, fmt.Errorf("values.%s: the class %q has no such value", strings.Join(unknown, ", values."), class.Name)
	}
	defaulting.Default(values, s)
	validator, _, err := validation.NewSchemaValidator(&internal)
	if err != nil {
		return nil, fmt.Errorf("class %s: schema: %w", class.Name, err)
	}
	if errs := validation.ValidateCustomResource(field.NewPath("values"), values, validator); len(errs) > 0 {
		return nil, errs.ToAggregate()
	}
	members := make([]any, 0, len(c.Members))
	for _, m := range c.Members {
		members = append(members, map[string]any{"name": m.Name})
	}
	values[reserved] = map[string]any{"cluster": c.Cluster, "pool": c.Pool, "members": members}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": api.GroupVersion.String(), "kind": "Provision",
		"metadata": map[string]any{"name": p.Name, "namespace": p.Namespace},
		"spec":     values,
	}}, nil
}
