// The comments // --8<-- mark the section the docs include.

package runs_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver/delivertest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/simnode"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// versionFront delivers only a config version, which is all the simulated nodes need. The SDK's
// front ends need a real chalkd, which envtest does not have.
type versionFront struct{ version string }

func (versionFront) BeforeStage(context.Context, *client.Conn, string) error { return nil }
func (versionFront) Progress(string, uint64) func(uint64)                    { return nil }
func (f versionFront) Version(context.Context, *client.Conn, string) (string, error) {
	return f.version, nil
}
func (f versionFront) Delivery(_ context.Context, _ *client.Conn, _ string, try time.Duration) (*nodev1.ApplyConfigRequest, engine.DeliveredConfig, error) {
	req := &nodev1.ApplyConfigRequest{Config: f.version}
	if try > 0 {
		req.Try = durationpb.New(try)
	}
	return req, engine.DeliveredConfig{Version: f.version}, nil
}
func (versionFront) Applied(string, *nodev1.ApplyConfigResponse)         {}
func (versionFront) Finish(_ context.Context, _ string, err error) error { return err }

// lab is a job's environment for the simulated nodes n1 and n2 of the cluster lab. They run config
// v0 and get v1, one at a time. The store is in memory, and the Lease is valid until lapse is set.
type lab struct {
	env   runs.Env
	sim   *simnode.Cluster
	store *engine.MemoryStore
	lapse atomic.Bool
}

type flagLease struct{ l *lab }

func (f flagLease) Check(time.Time) error {
	if f.l.lapse.Load() {
		return errors.New("the test's Lease lapsed")
	}
	return nil
}

func newLab(t *testing.T) *lab {
	t.Helper()
	nodes := []string{"n1", "n2"}
	l := &lab{store: &engine.MemoryStore{}}
	l.sim = simnode.New("lab", nil, nil, &simnode.Node{Name: "n1", Version: "v0"}, &simnode.Node{Name: "n2", Version: "v0"})
	view := l.sim.View(runs.ExecutorPrefix + "test")
	l.env = runs.Env{
		Cluster: delivertest.Cluster(t, nodes...), Nodes: view, Dial: view.Dial,
		Store: l.store, Lease: flagLease{l}, Executor: runs.ExecutorPrefix + "test",
		Rollout: fleet.NodesRollout{MaxUnavailable: 1}, Poll: time.Second,
		Front: versionFront{version: "v1"},
	}
	return l
}

func deliveryJob() runs.Job {
	return runs.Job{Kind: engine.KindDeliver, Nodes: []string{"n1", "n2"}, All: []string{"n1", "n2"}, Target: "sha256:t"}
}

// whenFirstApplied calls f once, when the first node gets a delivery.
func (l *lab) whenFirstApplied(f func()) {
	var once atomic.Bool
	l.sim.OnEvent = func(e simnode.Event) {
		if e.Kind == simnode.KindApply && once.CompareAndSwap(false, true) {
			f()
		}
	}
}

func versions(l *lab) []string {
	defer l.sim.Lock()()
	return []string{l.sim.Nodes["n1"].Version, l.sim.Nodes["n2"].Version}
}

// A delivery gives every node the new config, one at a time, with a token over every node. The
// record shows this.
func TestExecuteDelivers(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		rec, err := runs.Execute(t.Context(), l.env, deliveryJob())
		if err != nil {
			t.Fatal(err)
		}
		if rec.State != engine.Succeeded || rec.Kind != engine.KindDeliver || !strings.HasPrefix(rec.Executor, runs.ExecutorPrefix) || rec.Fence.Generation != 1 {
			t.Errorf("record %+v", rec)
		}
		if got := versions(l); !slices.Equal(got, []string{"v1", "v1"}) {
			t.Errorf("versions %q", got)
		}
		for _, n := range []string{"n1", "n2"} {
			if u := runs.Updates(rec)[n]; u.State != "Done" {
				t.Errorf("%s: %+v", n, u)
			}
		}
	})
}

// After its Lease has lapsed, a run sends nothing more. The next node keeps its config, and the
// run's error mentions the Lease.
func TestExecuteStopsSendingOnceTheLeaseLapses(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		l.whenFirstApplied(func() { l.lapse.Store(true) })
		_, err := runs.Execute(t.Context(), l.env, deliveryJob())
		if err == nil || !strings.Contains(err.Error(), "lease") {
			t.Fatalf("err = %v", err)
		}
		if got := versions(l); !slices.Equal(got, []string{"v1", "v0"}) {
			t.Errorf("versions %q", got)
		}
	})
}

// A run that is asked to stop does so at its next safe point. Resuming its record, for example
// after a controller restart, delivers to the other nodes. The run keeps its ID and gets the next
// token.
func TestExecuteStopsAtASafePointAndResumes(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		// --8<-- [start:stop-and-resume]
		l := newLab(t)
		stopper := engine.NewStopper()
		l.whenFirstApplied(func() { stopper.Stop() })
		stopped, err := runs.Execute(engine.WithStopper(t.Context(), stopper), l.env, deliveryJob())
		var se *engine.StoppedError
		if !errors.As(err, &se) || stopped.State != engine.Stopped || stopped.Reason != "requested" {
			t.Fatalf("err %v, record %+v", err, stopped)
		}
		if got := versions(l); !slices.Equal(got, []string{"v1", "v0"}) {
			t.Fatalf("versions %q", got)
		}
		l.sim.OnEvent = nil
		job := deliveryJob()
		job.Resume = stopped
		rec, err := runs.Execute(t.Context(), l.env, job)
		if err != nil {
			t.Fatal(err)
		}
		if rec.ID != stopped.ID || rec.State != engine.Succeeded || len(rec.Resumes) != 1 || rec.Fence.Generation != stopped.Fence.Generation+1 {
			t.Errorf("record %+v", rec)
		}
		// --8<-- [end:stop-and-resume]
		if got := versions(l); !slices.Equal(got, []string{"v1", "v1"}) {
			t.Errorf("versions %q", got)
		}
	})
}

// A renewal job takes a token over every node and gives the job's nodes new node certificates.
func TestExecuteRenews(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		secrets := nodetest.Secrets(t, "lab")
		l.env.Secrets = &secrets
		if _, err := runs.Execute(t.Context(), l.env, runs.Job{Kind: runs.KindRenew, Nodes: []string{"n1"}, All: []string{"n1", "n2"}}); err != nil {
			t.Fatal(err)
		}
		renewed := func(n string) bool {
			return slices.ContainsFunc(l.sim.Events(), func(e string) bool { return strings.Contains(e, n) && strings.Contains(e, "node certificate") })
		}
		if !renewed("n1") || renewed("n2") {
			t.Fatalf("renewals: %q", l.sim.Events())
		}
	})
}

// A job for pending revocations takes a token and only runs the revocations.
func TestExecuteRunsPendingRevocations(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newLab(t)
		if _, err := runs.Execute(t.Context(), l.env, runs.Job{Kind: runs.KindRevocations, All: []string{"n1", "n2"}}); err != nil {
			t.Fatal(err)
		}
		if got := versions(l); !slices.Equal(got, []string{"v0", "v0"}) {
			t.Errorf("versions %q", got)
		}
		if rec, _, err := l.store.Load(t.Context()); err != nil || rec == nil || rec.Fence.Generation != 1 || rec.ID != "" {
			t.Errorf("record %+v, %v", rec, err)
		}
	})
}

// upgradeLab returns a job's environment for the simulated nodes n1 and n2 of the cluster lab, and
// the image's reference by digest. The pool's image is in a registry and has a different root hash
// than the nodes run. The config is docs, plus a Registry that allows plain HTTP to that registry.
func upgradeLab(t *testing.T, docs string, secrets *clustersecrets.Secrets) (runs.Env, string) {
	t.Helper()
	tag, digest := nodetest.Image(t, otherRootHash)
	meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "fleet"} }
	objs := kube.Objects{
		Cluster: v1.Cluster{ObjectMeta: meta("lab"), Spec: v1.ClusterSpec{
			Images:  map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: tag}}},
			Configs: []v1.ConfigRef{{Name: "sys"}},
		}},
		MachinePools: []v1.MachinePool{{ObjectMeta: meta("p"), Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "lab"}, ImageName: "img",
			Machines: map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1"}, "n2": {Address: "10.0.0.2"}},
		}}},
		MachineConfigs: []v1.MachineConfig{{ObjectMeta: meta("sys"), Spec: v1.MachineConfigSpec{Documents: nodetest.Documents(docs + "---\n" + nodetest.InsecureRegistry(tag))}}},
	}
	fc, err := objs.Build(t.Context(), fleet.Options{})
	if err != nil {
		t.Fatal(err)
	}
	running := []byte(strings.Repeat("\xab", 32))
	sim := simnode.New("lab", nil, nil, &simnode.Node{Name: "n1", Running: running}, &simnode.Node{Name: "n2", Running: running})
	view := sim.View(runs.ExecutorPrefix + "test")
	return runs.Env{
		Cluster: deliver.NewCluster(fc, nil, nil), Nodes: view, Dial: view.Dial, Secrets: secrets,
		Store: &engine.MemoryStore{}, Lease: engine.FileLease{}, Executor: runs.ExecutorPrefix + "test",
		Rollout: fleet.NodesRollout{MaxUnavailable: 1},
	}, digest
}

var (
	otherRootHash = strings.Repeat("cd", 32)
	upgradeJob    = runs.Job{Kind: engine.KindUpgrade, Nodes: []string{"n1", "n2"}, All: []string{"n1", "n2"}}
)

// An upgrade plans the image of its pool for each node, which the node pulls from the registry, and
// delivers the config from the cluster's documents with it. The config adds an encrypted volume,
// whose fallback is the node's recovery key from the secrets store.
func TestPlanUpgradeFromThePoolsImage(t *testing.T) {
	secrets := nodetest.Secrets(t, "lab")
	env, digest := upgradeLab(t, nodetest.SystemDisk+"---\n"+nodetest.Network, &secrets)
	p, err := runs.Plan(t.Context(), env, upgradeJob)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if order := p.Engine.Order(); !slices.Equal(order, []string{"n1", "n2"}) {
		t.Errorf("order %q", order)
	}
	for _, n := range []string{"n1", "n2"} {
		if p.Engine.Delivery(n) == nil {
			t.Errorf("%s: the upgrade delivers no config", n)
		}
	}
	if p.Record.Kind != engine.KindUpgrade || p.Resume {
		t.Errorf("record %+v", p.Record)
	}
	// The nodes pull the image by digest, like an install does. The record has the image's root
	// hash and tag.
	if images := p.Record.Inputs.Images; len(images) != 1 {
		t.Errorf("image inputs %+v", images)
	}
	for name, ii := range p.Record.Inputs.Images {
		if ii.To != otherRootHash || ii.Source != digest || !slices.Equal(ii.Nodes, []string{"n1", "n2"}) {
			t.Errorf("image input %s: %+v, want %s from %s", name, ii, otherRootHash, digest)
		}
	}
}

// A config that adds an encrypted volume with a password as its fallback is refused, because the
// controller has nobody to ask for the password.
func TestPlanRefusesAPasswordFallback(t *testing.T) {
	secrets := nodetest.Secrets(t, "lab")
	disk := strings.Replace(nodetest.SystemDisk, "spec: {", "spec: {encryption: {fallback: password}, ", 1)
	env, _ := upgradeLab(t, disk+"---\n"+nodetest.Network, &secrets)
	if _, err := runs.Plan(t.Context(), env, upgradeJob); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("err = %v, want a refusal of the password", err)
	}
}
