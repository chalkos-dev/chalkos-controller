package controllers

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

func TestReleased(t *testing.T) {
	annotated := map[string]string{v1.AnnotationRelease: "true"}
	for _, c := range []struct {
		name     string
		c        v1.Cluster
		asked    bool
		released bool
	}{
		{"no annotation", v1.Cluster{Spec: v1.ClusterSpec{Paused: true}}, false, false},
		{"paused and annotated", v1.Cluster{ObjectMeta: metav1.ObjectMeta{Annotations: annotated}, Spec: v1.ClusterSpec{Paused: true}}, true, true},
		{"annotated, not paused", v1.Cluster{ObjectMeta: metav1.ObjectMeta{Annotations: annotated}}, true, false},
		{"annotated false", v1.Cluster{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{v1.AnnotationRelease: "false"}}, Spec: v1.ClusterSpec{Paused: true}}, false, false},
	} {
		if asked, rel := releaseAsked(&c.c), released(&c.c); asked != c.asked || rel != c.released {
			t.Errorf("%s: asked %v, released %v", c.name, asked, rel)
		}
	}
}
