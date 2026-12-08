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

// digestOf is the digest of a reference by digest, repository@sha256:….
func digestOf(ref string) string { return ref[strings.LastIndex(ref, "@")+1:] }

// pinnedTo checks the Cluster c's pin of img and its ImagesPinned condition, and the root hash
// its Machine n1 should run.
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

// The controller pins the tag of an image to the digest it names first, and the nodes' image
// stays that one when the tag moves: the Cluster says the tag moved, and once the operator asks
// it to resolve the tag again, the new digest is pinned and the nodes get its image.
func TestATagIsPinnedUntilResolvedAgain(t *testing.T) {
	ns := namespace(t)
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	first := digestOf(nodetest.Push(t, tag, nodetest.RootHash))
	installCluster(t, ns, tag, nodetest.Secrets(t, "c"), v1.MachineSettings{}, true)
	eventually(t, pinnedTo(t, ns, tag, first, controllers.ReasonPinned, nodetest.RootHash))

	second := digestOf(nodetest.Push(t, tag, otherRootHash))
	eventually(t, pinnedTo(t, ns, tag, first, controllers.ReasonTagMoved, nodetest.RootHash))
	// The message names both digests by their first 12 hex characters.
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
}
