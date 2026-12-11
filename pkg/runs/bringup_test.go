package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	imagecontract "github.com/chalkos-dev/chalkos/pkg/contract"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver/delivertest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/simnode"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// bootstrapDescriptor bootstraps the cluster on cp1 and has the other nodes join, as chalkos's
// bring-up tests do.
const bootstrapDescriptor = `{"apiVersion": "orchestration.chalkos.dev/v1alpha1", "flavor": "chalktest",
	"facts": {"hook": "facts"},
	"roles": {"coordinator": "node.name.startsWith('cp')"},
	"bootstrap": {"select": "role.coordinator", "actions": [{"hook": "bootstrap", "on": "target"}],
		"clusterId": "string(steps.bootstrap.facts.id)", "clusterIdOf": "node.status.chalktest.id"},
	"join": {"order": [{"select": "role.coordinator", "maxParallel": 1}, {"select": "!role.coordinator"}],
		"joined": "node.status.chalktest.joined", "timeout": "1ns"}}`

// clusterFacts are what the descriptor's hooks answer of a node.
type clusterFacts struct {
	ID     string `json:"id"`
	Joined bool   `json:"joined"`
}

// upLab is a job's environment over the uninitialized cluster lab of cp1 and w1, whose image
// declares a bootstrap. The secrets store the controller would write back is stored, which
// UpdateSecrets reads and writes as a Kubernetes Secret would be.
type upLab struct {
	env    runs.Env
	sim    *simnode.Cluster
	stored clustersecrets.Secrets
	writes int
	lapse  bool
}

func (l *upLab) Check(time.Time) error {
	if l.lapse {
		return errors.New("the test's Lease lapsed")
	}
	return nil
}

func newUpLab(t *testing.T) *upLab {
	t.Helper()
	path := delivertest.Lab(t, "cp1", "w1")
	image := filepath.Join(filepath.Dir(path), "images", "test-metal")
	table := simnode.Table(t, secretstest.Flavor,
		hook.Read("facts", func(context.Context, hook.Call, hook.None) hook.Result[clusterFacts] {
			return hook.OK(clusterFacts{}, "")
		}),
		hook.Write("bootstrap", func(context.Context, hook.Call, hook.None) hook.Result[clusterFacts] {
			return hook.OK(clusterFacts{}, "")
		},
			hook.Reasons("BOOTSTRAPPED")))
	declared, err := json.Marshal(secretstest.Declarations())
	if err != nil {
		t.Fatal(err)
	}
	delivertest.WriteFile(t, filepath.Join(image, "orchestration.json"), bootstrapDescriptor)
	delivertest.WriteFile(t, filepath.Join(image, "hooks.json"), string(table))
	delivertest.WriteFile(t, filepath.Join(image, imagecontract.SecretsFile), string(declared))
	fc := delivertest.Load(t, path)
	var nodes []*simnode.Node
	for _, n := range []string{"cp1", "w1"} {
		nodes = append(nodes, &simnode.Node{Name: n, Version: "v0",
			HookFacts: map[string]map[string]any{"facts": {"id": "c1", "joined": true}, "bootstrap": {"id": "c1"}}})
	}
	l := &upLab{sim: simnode.New("lab", []byte(bootstrapDescriptor), table, nodes...), stored: secretstest.Cluster(t, "lab", time.Now())}
	secrets, err := l.stored.Clone()
	if err != nil {
		t.Fatal(err)
	}
	view := l.sim.View(runs.ExecutorPrefix + "test")
	l.env = runs.Env{
		Cluster: deliver.NewCluster(fc, nil, nil), Nodes: view, Dial: view.Dial, Secrets: &secrets,
		UpdateSecrets: func(_ context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
			s, err := l.stored.Clone()
			if err != nil {
				return s, err
			}
			changed, err := change(&s)
			if err != nil || !changed {
				return s, err
			}
			l.stored, l.writes = s, l.writes+1
			return l.stored.Clone()
		},
		Store: &engine.MemoryStore{}, Lease: l, Executor: runs.ExecutorPrefix + "test",
		Rollout: fleet.NodesRollout{MaxUnavailable: 1}, Poll: time.Second,
		Front: versionFront{version: "v1"},
	}
	return l
}

// bootstrapped reports whether the bring-up called the bootstrap hook on a node.
func (l *upLab) bootstrapped() bool {
	for _, e := range l.sim.History() {
		if e.Kind == simnode.KindHook && e.Hook == "bootstrap" {
			return true
		}
	}
	return false
}

// A bring-up alone bootstraps the cluster and records it through UpdateSecrets: in the store it
// writes back and in the secrets the run cuts the joining nodes' materials from.
func TestExecuteBringsUpAndRecordsTheBootstrap(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newUpLab(t)
		rec, err := runs.Execute(t.Context(), l.env, runs.Job{All: []string{"cp1", "w1"}})
		if err != nil || rec != nil {
			t.Fatalf("Execute = %+v, %v", rec, err)
		}
		if !l.bootstrapped() {
			t.Error("no bootstrap")
		}
		if i := l.stored.Initialized; i == nil || i.ID != "c1" || l.writes != 1 {
			t.Errorf("stored initialized %+v after %d writes", i, l.writes)
		}
		if i := l.env.Secrets.Initialized; i == nil || i.ID != "c1" {
			t.Errorf("the run's secrets record %+v", i)
		}
	})
}

// Only a new delivery and a bring-up alone bring the cluster up, as chalkctl config apply does: an
// upgrade and a resume reach the nodes they change only, so a node that is down stops neither.
func TestExecuteBringsUpOnlyForANewDelivery(t *testing.T) {
	stopped := &engine.Record{ID: "lab-1", Cluster: "lab", Kind: engine.KindDeliver, Executor: runs.ExecutorPrefix + "test",
		State: engine.Stopped, Inputs: engine.Inputs{Nodes: []string{"cp1", "w1"}, MaxUnavailable: 1}}
	for _, tc := range []struct {
		name string
		job  runs.Job
		want bool
	}{
		{"bring-up", runs.Job{}, true},
		{"delivery", runs.Job{Kind: engine.KindDeliver, Nodes: []string{"cp1", "w1"}}, true},
		{"upgrade", runs.Job{Kind: engine.KindUpgrade, Nodes: []string{"cp1", "w1"}}, false},
		{"resume", runs.Job{Kind: engine.KindDeliver, Nodes: []string{"cp1", "w1"}, Resume: stopped}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t *testing.T) {
				l := newUpLab(t)
				tc.job.All = []string{"cp1", "w1"}
				// The upgrade and the resume may fail past the bring-up: only whether it ran counts.
				_, _ = runs.Execute(t.Context(), l.env, tc.job)
				if got := l.bootstrapped(); got != tc.want {
					t.Errorf("bootstrapped %t, want %t", got, tc.want)
				}
			})
		})
	}
}

// A bring-up calls no node once the Lease lapsed, or when nothing writes the bootstrap back to the
// secrets store, which would leave the cluster initialized but not recorded.
func TestBringUpRefusesBeforeCallingANode(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*upLab)
	}{
		{"lease", "Lease", func(l *upLab) { l.lapse = true }},
		{"write-back", "writes", func(l *upLab) { l.env.UpdateSecrets = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t *testing.T) {
				l := newUpLab(t)
				tc.change(l)
				if err := runs.BringUp(t.Context(), l.env); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("BringUp = %v, want an error naming %q", err, tc.want)
				}
				if h := l.sim.History(); len(h) != 0 {
					t.Errorf("the nodes were called: %v", l.sim.Events())
				}
			})
		})
	}
}

// A bring-up reports each node it found joined through OnJoined: the one that bootstrapped and
// the one that joined.
func TestBringUpReportsJoinedNodes(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newUpLab(t)
		var joined []string
		l.env.OnJoined = func(_ context.Context, node string) { joined = append(joined, node) }
		if err := runs.BringUp(t.Context(), l.env); err != nil {
			t.Fatal(err)
		}
		if want := []string{"cp1", "w1"}; !slices.Equal(joined, want) {
			t.Errorf("joined %v, want %v", joined, want)
		}
	})
}

// A later bring-up reports a node that holds materials already only when Await names it, as a
// replacement whose report a stopped bring-up lost.
func TestBringUpAwaitsNodesWithMaterials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		await []string
		want  []string
	}{
		{"await", []string{"w1"}, []string{"w1"}},
		{"none", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t *testing.T) {
				l := newUpLab(t)
				if err := runs.BringUp(t.Context(), l.env); err != nil {
					t.Fatal(err)
				}
				var joined []string
				l.env.OnJoined = func(_ context.Context, node string) { joined = append(joined, node) }
				l.env.Await = tc.await
				if err := runs.BringUp(t.Context(), l.env); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(joined, tc.want) {
					t.Errorf("joined %v, want %v", joined, tc.want)
				}
			})
		})
	}
}
