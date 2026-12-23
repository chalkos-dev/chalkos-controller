package provision

import (
	"fmt"
	"slices"
	"sync"

	"github.com/kubernetes-sigs/kro/pkg/features"
	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	"github.com/kubernetes-sigs/kro/pkg/graphengine/registry"
	"github.com/kubernetes-sigs/kro/pkg/graphengine/rgdadapter"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// gate enables KRO's omit() once per process, because KRO's feature gates are global.
var gate sync.Once

// Engine compiles classes and renders them for Provisions. It caches compiled programs by the
// class's name, schema and resources, so a class is compiled once per change. It is safe for
// concurrent use.
type Engine struct {
	compiler rgdadapter.Compiler
	cache    *registry.Registry
}

// NewEngine returns an Engine that uses the compiler c, for example compiler.NewCompiler with the
// manager's config.
func NewEngine(c rgdadapter.Compiler) *Engine {
	gate.Do(func() {
		if err := features.FeatureGate.Set("CELOmitFunction=true"); err != nil {
			panic(fmt.Sprintf("KRO's feature gate CELOmitFunction: %v", err))
		}
	})
	return &Engine{compiler: c, cache: registry.New()}
}

// Runtime renders the class for an instance made by Instance. A Runtime can only be used once.
func (e *Engine) Runtime(class *api.ProvisionClass, instance *unstructured.Unstructured) (*krort.Runtime, error) {
	rgd, err := toRGD(class)
	if err != nil {
		return nil, err
	}
	rt, _, err := rgdadapter.BuildRuntimeForInstanceCached(rgd, instance, e.compiler, e.cache)
	if err != nil {
		return nil, fmt.Errorf("class %s: %w", class.Name, err)
	}
	return rt, nil
}

// Checked is a compiled class: its resources in dependency order, and the fleet.chalkos.dev kinds
// it creates.
type Checked struct {
	Nodes   []CheckedNode
	Outputs []string
}

// CheckedNode is a resource of a compiled class.
type CheckedNode struct {
	ID       string
	Template bool
	GVR      schema.GroupVersionResource
	Kind     string
}

// Check compiles the class and checks the controller's own rules: apiVersion and kind must be fixed
// and namespaced, templates must not set a namespace, resources may only be templates or
// externalRefs, externalRefs must not read Secrets, and Machines must be named after the members
// (machineRules).
func (e *Engine) Check(class *api.ProvisionClass) (Checked, error) {
	probe := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": api.GroupVersion.String(), "kind": "Provision",
		"metadata": map[string]any{"name": class.Name, "namespace": "check"}, "spec": map[string]any{},
	}}
	rt, err := e.Runtime(class, probe)
	if err != nil {
		return Checked{}, err
	}
	prog := rt.Program()
	var c Checked
	var machines []string
	for _, id := range prog.TopologicalOrder {
		n := prog.Nodes[id]
		switch n.Kind {
		case compiler.NodeKindDef:
			continue
		case compiler.NodeKindTemplate, compiler.NodeKindRef:
		default:
			return Checked{}, fmt.Errorf("resource %s: a class has templates and externalRefs alone", id)
		}
		if n.DynamicGVK {
			return Checked{}, fmt.Errorf("resource %s: its apiVersion and kind must be fixed", id)
		}
		if !n.Namespaced {
			return Checked{}, fmt.Errorf("resource %s: %s is cluster-scoped; a class makes and reads namespaced objects alone", id, n.GVR.Resource)
		}
		// The controller may get every Secret of the namespace, for the secrets stores. No grant of a
		// platform admin would stand between a class and a cluster's keys.
		if n.Kind == compiler.NodeKindRef && n.GVR.Group == "" && n.GVR.Resource == "secrets" {
			return Checked{}, fmt.Errorf("resource %s: an externalRef reads no Secret, since a class could copy its values into any object; pass the Secret's name on to what uses it", id)
		}
		kind := n.Object.GetKind()
		cn := CheckedNode{ID: id, Template: n.Kind == compiler.NodeKindTemplate, GVR: n.GVR, Kind: kind}
		c.Nodes = append(c.Nodes, cn)
		if cn.Template && n.GVR.Group == api.GroupVersion.Group {
			if !slices.Contains(c.Outputs, kind) {
				c.Outputs = append(c.Outputs, kind)
			}
			if kind == "Machine" {
				machines = append(machines, id)
			}
		}
	}
	slices.Sort(c.Outputs)
	if err := machineRules(class, machines); err != nil {
		return Checked{}, err
	}
	return c, nil
}
