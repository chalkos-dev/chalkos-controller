package v1alpha1_test

import (
	"os"
	"regexp"
	"testing"

	"cel.dev/cel-go/cel"
)

// markerRule returns the CEL rule of an XValidation marker in the file. pattern must match the rule
// and everything after it up to the field or type.
func markerRule(t *testing.T, file, pattern string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`XValidation:rule="([^"]*)"` + pattern).FindSubmatch(src)
	if m == nil {
		t.Fatalf("%s has no XValidation rule before %s", file, pattern)
	}
	return string(m[1])
}

// evalRule evaluates a CEL rule like the API server does. vars contains self and, for a transition
// rule, oldSelf, as decoded JSON objects.
func evalRule(t *testing.T, rule string, vars map[string]any) bool {
	t.Helper()
	opts := []cel.EnvOption{cel.OptionalTypes()}
	for name := range vars {
		opts = append(opts, cel.Variable(name, cel.MapType(cel.StringType, cel.DynType)))
	}
	env, err := cel.NewEnv(opts...)
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile(rule)
	if iss.Err() != nil {
		t.Fatal(iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := prg.Eval(vars)
	if err != nil {
		t.Fatal(err)
	}
	return out.Value() == true
}

// A Provision must set exactly one of poolRef and clusterRef, and must set replicas if and only if
// it has a poolRef.
func TestProvisionRules(t *testing.T) {
	one := markerRule(t, "provision_types.go", `,message="a Provision names exactly one of poolRef and clusterRef"`)
	replicas := markerRule(t, "provision_types.go", `,message="replicas needs a poolRef`)
	poolReplicas := markerRule(t, "provision_types.go", `,message="a Provision of a pool needs replicas`)
	pool := map[string]any{"name": "workers"}
	cluster := map[string]any{"name": "prod"}
	for _, c := range []struct {
		self                    map[string]any
		one, reps, poolReplicas bool
	}{
		{map[string]any{"poolRef": pool}, true, true, false},
		{map[string]any{"poolRef": pool, "replicas": 3}, true, true, true},
		{map[string]any{"poolRef": pool, "replicas": 0}, true, true, true},
		{map[string]any{"clusterRef": cluster}, true, true, true},
		{map[string]any{"clusterRef": cluster, "replicas": 1}, true, false, true},
		{map[string]any{"poolRef": pool, "clusterRef": cluster}, false, true, false},
		{map[string]any{}, false, true, true},
	} {
		if got := evalRule(t, one, map[string]any{"self": c.self}); got != c.one {
			t.Errorf("exactly-one rule on %v = %v, want %v", c.self, got, c.one)
		}
		if got := evalRule(t, replicas, map[string]any{"self": c.self}); got != c.reps {
			t.Errorf("replicas rule on %v = %v, want %v", c.self, got, c.reps)
		}
		if got := evalRule(t, poolReplicas, map[string]any{"self": c.self}); got != c.poolReplicas {
			t.Errorf("pool replicas rule on %v = %v, want %v", c.self, got, c.poolReplicas)
		}
	}
}

// A Provision's poolRef and clusterRef cannot be changed, added or removed.
func TestProvisionRefsAreImmutable(t *testing.T) {
	rule := markerRule(t, "provision_types.go", `,message="poolRef and clusterRef are immutable"`)
	a := map[string]any{"poolRef": map[string]any{"name": "a"}}
	b := map[string]any{"poolRef": map[string]any{"name": "b"}}
	c := map[string]any{"clusterRef": map[string]any{"name": "a"}}
	for _, tc := range []struct {
		old, new map[string]any
		want     bool
	}{
		{a, a, true}, {a, b, false}, {a, c, false}, {c, c, true},
	} {
		if got := evalRule(t, rule, map[string]any{"self": tc.new, "oldSelf": tc.old}); got != tc.want {
			t.Errorf("%v → %v = %v, want %v", tc.old, tc.new, got, tc.want)
		}
	}
}

// A class resource must have exactly one of template and externalRef. An externalRef cannot be
// combined with forEach.
func TestProvisionResourceRules(t *testing.T) {
	one := markerRule(t, "provision_types.go", `,message="a resource has exactly one of template and externalRef"`)
	each := markerRule(t, "provision_types.go", `,message="an externalRef takes no forEach"`)
	tpl := map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}
	ref := map[string]any{"apiVersion": "v1", "kind": "Pod"}
	forEach := []any{map[string]any{"m": "${schema.spec.chalkos.members}"}}
	for _, c := range []struct {
		self      map[string]any
		one, each bool
	}{
		{map[string]any{"id": "a", "template": tpl}, true, true},
		{map[string]any{"id": "a", "template": tpl, "forEach": forEach}, true, true},
		{map[string]any{"id": "a", "externalRef": ref}, true, true},
		{map[string]any{"id": "a", "externalRef": ref, "forEach": forEach}, true, false},
		{map[string]any{"id": "a", "template": tpl, "externalRef": ref}, false, true},
		{map[string]any{"id": "a"}, false, true},
	} {
		if got := evalRule(t, one, map[string]any{"self": c.self}); got != c.one {
			t.Errorf("one rule on %v = %v, want %v", c.self, got, c.one)
		}
		if got := evalRule(t, each, map[string]any{"self": c.self}); got != c.each {
			t.Errorf("forEach rule on %v = %v, want %v", c.self, got, c.each)
		}
	}
}

// An externalRef must set exactly one of metadata.name and metadata.selector.
func TestExternalRefRule(t *testing.T) {
	rule := markerRule(t, "provision_types.go", `,message="an externalRef names exactly one of metadata.name and metadata.selector"`)
	for _, c := range []struct {
		metadata map[string]any
		want     bool
	}{
		{map[string]any{"name": "x"}, true},
		{map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"a": "b"}}}, true},
		{map[string]any{}, false},
		{map[string]any{"name": "x", "selector": map[string]any{}}, false},
	} {
		self := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": c.metadata}
		if got := evalRule(t, rule, map[string]any{"self": self}); got != c.want {
			t.Errorf("rule on %v = %v, want %v", c.metadata, got, c.want)
		}
	}
}
