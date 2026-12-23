// The comments // --8<-- mark the section the docs include.

package controllers_test

import (
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// digestOf returns the digest of a reference in the form repository@sha256:….
func digestOf(ref string) string { return ref[strings.LastIndex(ref, "@")+1:] }

// pinnedTo checks the Cluster c's pin of img, its ImagesPinned condition, and the desired root hash
// of its Machine n1.
func pinnedTo(t *testing.T, ns, tag, digest, reason, rootHash string) func() error {
	return func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if pin := c.Status.Images["img"]; pin.Reference != tag || pin.Digest != digest || pin.ResolvedAt == nil {
			return fmt.Errorf("pin %+v, want %s", pin, digest)
		}
		if _, ok := c.Annotations[controllers.AnnotationResolveImages]; ok {
			return fmt.Errorf("the annotation %s stays", controllers.AnnotationResolveImages)
		}
		if err := condition(c.Status.Conditions, controllers.ConditionImagesPinned, map[bool]metav1.ConditionStatus{true: metav1.ConditionTrue, false: metav1.ConditionFalse}[reason == controllers.ReasonPinned], reason); err != nil {
			return err
		}
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != rootHash {
				return fmt.Errorf("os %+v, want the desired root hash %s", m.Status.OS, rootHash)
			}
			return nil
		})
	}
}

// A tag is pinned to its first digest. When the tag moves, the Cluster reports it, but the nodes
// keep their image. Once the operator asks to resolve the tag again, the new digest is pinned and
// the nodes get the new image.
func TestATagIsPinnedUntilResolvedAgain(t *testing.T) {
	// --8<-- [start:moved]
	ns := namespace(t)
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	first := digestOf(nodetest.Push(t, tag, nodetest.RootHash))
	installCluster(t, ns, tag, nodetest.Secrets(t, "c"), v1.MachineSettings{}, true)
	eventually(t, pinnedTo(t, ns, tag, first, controllers.ReasonPinned, nodetest.RootHash))

	second := digestOf(nodetest.Push(t, tag, otherRootHash))
	eventually(t, pinnedTo(t, ns, tag, first, controllers.ReasonTagMoved, nodetest.RootHash))
	// The message shows the first 12 hex characters of both digests.
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil {
		t.Fatal(err)
	}
	if c := meta.FindStatusCondition(cl.Status.Conditions, controllers.ConditionImagesPinned); !strings.Contains(c.Message, second[:19]+"…") || !strings.Contains(c.Message, first[:19]+"…") {
		t.Errorf("ImagesPinned = %q, want %s… and %s…", c.Message, second[:19], first[:19])
	}
	eventually(t, func() error { return event(t, ns, "c", "TagMoved") })

	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Annotations = map[string]string{controllers.AnnotationResolveImages: "now"}
	})
	eventually(t, pinnedTo(t, ns, tag, second, controllers.ReasonPinned, otherRootHash))
	eventually(t, func() error { return event(t, ns, "c", "ImagesResolved") })
	// --8<-- [end:moved]
}

// A tag that becomes an index of several architectures changes no node until it is resolved again.
// The index's digest is then pinned, and each Machine gets the image of its architecture.
func TestATagThatNamesAnIndex(t *testing.T) {
	ns := namespace(t)
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	single := digestOf(nodetest.Push(t, tag, nodetest.RootHash))
	installCluster(t, ns, tag, nodetest.Secrets(t, "c"), v1.MachineSettings{}, true)
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		p.Spec.Machines["n2"] = v1.MachineSettings{Architecture: "arm64"}
	})
	eventually(t, pinnedTo(t, ns, tag, single, controllers.ReasonPinned, nodetest.RootHash))

	x86, arm64 := strings.Repeat("12", 32), strings.Repeat("34", 32)
	index, _ := nodetest.PushIndex(t, tag, map[string]string{"x86-64": x86, "arm64": arm64})
	eventually(t, pinnedTo(t, ns, tag, single, controllers.ReasonTagMoved, nodetest.RootHash))

	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Annotations = map[string]string{controllers.AnnotationResolveImages: "now"}
	})
	eventually(t, pinnedTo(t, ns, tag, digestOf(index), controllers.ReasonPinned, x86))
	eventually(t, func() error {
		return machine(t, ns, "n2", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != arm64 {
				return fmt.Errorf("os %+v, want the desired root hash %s", m.Status.OS, arm64)
			}
			return nil
		})
	})
}

// A Cluster keeps its pin if the tag now names an index without the architecture of one of its
// Machines, also when the images are resolved again. The controller could not tell the desired image
// of that Machine, and would start no run of the Cluster.
func TestAnIndexWithoutAnArchitectureIsNotPinned(t *testing.T) {
	ns := namespace(t)
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	first, _ := nodetest.PushIndex(t, tag, map[string]string{"x86-64": strings.Repeat("12", 32), "arm64": strings.Repeat("34", 32)})
	installCluster(t, ns, tag, nodetest.Secrets(t, "c"), v1.MachineSettings{}, true)
	eventually(t, pinnedTo(t, ns, tag, digestOf(first), controllers.ReasonPinned, strings.Repeat("12", 32)))
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		p.Spec.Machines["n2"] = v1.MachineSettings{Architecture: "arm64"}
	})

	nodetest.PushIndex(t, tag, map[string]string{"x86-64": strings.Repeat("56", 32)})
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Annotations = map[string]string{controllers.AnnotationResolveImages: "now"}
	})
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if err := condition(c.Status.Conditions, controllers.ConditionImagesPinned, metav1.ConditionFalse, controllers.ReasonImagesUnread); err != nil {
			return err
		}
		if cond := meta.FindStatusCondition(c.Status.Conditions, controllers.ConditionImagesPinned); !strings.Contains(cond.Message, "arm64") {
			return fmt.Errorf("ImagesPinned = %q, want the missing architecture", cond.Message)
		}
		if pin := c.Status.Images["img"]; pin.Digest != digestOf(first) {
			return fmt.Errorf("pin %+v, want %s", pin, digestOf(first))
		}
		if _, ok := c.Annotations[controllers.AnnotationResolveImages]; !ok {
			return fmt.Errorf("the annotation %s was removed", controllers.AnnotationResolveImages)
		}
		return machine(t, ns, "n2", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != strings.Repeat("34", 32) {
				return fmt.Errorf("os %+v, want the desired root hash of the pinned index", m.Status.OS)
			}
			return nil
		})
	})
}
