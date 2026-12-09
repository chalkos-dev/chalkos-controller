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

func TestReleaseStatus(t *testing.T) {
	annotated := metav1.ObjectMeta{Annotations: map[string]string{v1.AnnotationRelease: "true"}}
	for _, c := range []struct {
		name    string
		c       v1.Cluster
		holding []string
		reason  string
		stop    bool
	}{
		{"no annotation", v1.Cluster{Spec: v1.ClusterSpec{Paused: true}}, nil, "", false},
		{"not paused", v1.Cluster{ObjectMeta: annotated}, []string{"n1"}, ReasonNotPaused, false},
		{"holding", v1.Cluster{ObjectMeta: annotated, Spec: v1.ClusterSpec{Paused: true}}, []string{"n1", "w3"}, ReasonReleasing, true},
		{"released", v1.Cluster{ObjectMeta: annotated, Spec: v1.ClusterSpec{Paused: true}}, nil, ReasonReleased, true},
	} {
		cond, stop := releaseStatus(&c.c, c.holding)
		reason := ""
		if cond != nil {
			reason = cond.Reason
			want := metav1.ConditionFalse
			if reason == ReasonReleased {
				want = metav1.ConditionTrue
			}
			if cond.Status != want || cond.Type != v1.ConditionReleased {
				t.Errorf("%s: condition %+v", c.name, cond)
			}
		}
		if reason != c.reason || stop != c.stop {
			t.Errorf("%s: reason %q, stop %v", c.name, reason, stop)
		}
	}
}
