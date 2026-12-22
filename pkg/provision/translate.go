// Package provision evaluates the graph of a ProvisionClass for a Provision with KRO's engine and
// applies the result. It decides which members a Provision has, applies the rendered objects and
// removes old ones in order. All of the controller's KRO imports are in this package.
package provision

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	krov1 "github.com/kubernetes-sigs/kro/api/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// reserved is the key in schema.spec where the controller passes a class the data about its
// Provision.
const reserved = "chalkos"

// chalkosSchema is the SimpleSchema of schema.spec.chalkos. It is added to every class's schema.
var chalkosSchema = map[string]any{
	"cluster": "string",
	"pool":    "string",
	"members": "[]chalkosMember",
}

// chalkosTypes are the custom types used in chalkosSchema.
var chalkosTypes = map[string]any{
	"chalkosMember": map[string]any{"name": "string"},
}

// decodeObject decodes j, which is a JSON object or nil. Numbers become int64 or float64.
func decodeObject(j *apiextensionsv1.JSON) (map[string]any, error) {
	m := map[string]any{}
	if j == nil || len(j.Raw) == 0 {
		return m, nil
	}
	if err := utiljson.Unmarshal(j.Raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// rawJSON converts v, which may only contain JSON values, to a RawExtension.
func rawJSON(v any) runtime.RawExtension {
	raw, _ := json.Marshal(v)
	return runtime.RawExtension{Raw: raw}
}

// classSchema returns the class's schema and types as written. It returns an error if they use
// reserved names.
func classSchema(class *api.ProvisionClass) (spec, types map[string]any, err error) {
	if spec, err = decodeObject(class.Spec.Schema); err != nil {
		return nil, nil, fmt.Errorf("schema: %w", err)
	}
	if _, ok := spec[reserved]; ok {
		return nil, nil, fmt.Errorf("schema.%s is reserved for what the controller passes down", reserved)
	}
	if types, err = decodeObject(class.Spec.Types); err != nil {
		return nil, nil, fmt.Errorf("types: %w", err)
	}
	for name := range types {
		if strings.HasPrefix(name, reserved) {
			return nil, nil, fmt.Errorf("types.%s: type names starting with %s are reserved", name, reserved)
		}
	}
	return spec, types, nil
}

// toRGD converts the class to a ResourceGraphDefinition, with chalkos added to the schema. It only
// exists in memory, and KRO never creates a CRD from it.
func toRGD(class *api.ProvisionClass) (*krov1.ResourceGraphDefinition, error) {
	spec, types, err := classSchema(class)
	if err != nil {
		return nil, err
	}
	spec[reserved] = chalkosSchema
	maps.Copy(types, chalkosTypes)
	rgd := &krov1.ResourceGraphDefinition{ObjectMeta: metav1.ObjectMeta{Name: class.Name}}
	rgd.Spec.Schema = &krov1.Schema{
		Kind: "Provision", Group: api.GroupVersion.Group, APIVersion: api.GroupVersion.Version,
		Spec: rawJSON(spec), Types: rawJSON(types),
	}
	for _, r := range class.Spec.Resources {
		res := &krov1.Resource{ID: r.ID, ReadyWhen: r.ReadyWhen, IncludeWhen: r.IncludeWhen}
		for _, f := range r.ForEach {
			res.ForEach = append(res.ForEach, krov1.ForEachDimension(f))
		}
		switch {
		case r.Template != nil:
			tpl, err := decodeObject(r.Template)
			if err != nil {
				return nil, fmt.Errorf("resource %s: %w", r.ID, err)
			}
			if md, _ := tpl["metadata"].(map[string]any); md["namespace"] != nil {
				return nil, fmt.Errorf("resource %s names a namespace; every object is in the Provision's namespace", r.ID)
			}
			res.Template = runtime.RawExtension{Raw: r.Template.Raw}
		case r.ExternalRef != nil:
			ref := &krov1.ExternalRef{APIVersion: r.ExternalRef.APIVersion, Kind: r.ExternalRef.Kind}
			ref.Metadata.Name = r.ExternalRef.Metadata.Name
			if s := r.ExternalRef.Metadata.Selector; s != nil {
				ref.Metadata.Selector = rawJSON(s)
			}
			res.ExternalRef = ref
		}
		rgd.Spec.Resources = append(rgd.Spec.Resources, res)
	}
	return rgd, nil
}
