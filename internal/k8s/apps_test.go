package k8s

import (
	"testing"
	"time"

	gatewayapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/lukasdietrich/glance-k8s/internal/k8s/api"
)

const testNamespace = "rook-ceph"

// mgrDeployment models a Rook mgr Deployment: both mgr Deployments share
// the same template labels and differ only in ceph_daemon_id.
func mgrDeployment(id string, templateLabels map[string]string) Workload {
	labels := map[string]string{"app": "rook-ceph-mgr", "ceph_daemon_id": id}
	for k, v := range templateLabels {
		labels[k] = v
	}

	var d api.Deployment
	d.Name = "rook-ceph-mgr-" + id
	d.Namespace = testNamespace
	d.Spec.Selector = &api.LabelSelector{MatchLabels: map[string]string{"app": "rook-ceph-mgr", "ceph_daemon_id": id}}
	d.Spec.Template.Labels = labels

	return &deployment{d}
}

func mgrPod(id, role string) api.Pod {
	var p api.Pod
	p.Name = "rook-ceph-mgr-" + id + "-5d8f9c7b4-x2k9q"
	p.Namespace = testNamespace
	p.Labels = map[string]string{
		"app": "rook-ceph-mgr", "ceph_daemon_id": id, "mgr_role": role,
		"pod-template-hash": "5d8f9c7b4",
	}
	p.OwnerReferences = []api.OwnerReference{
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "rook-ceph-mgr-" + id + "-5d8f9c7b4", Controller: ptr(true)},
	}

	return p
}

func ptr[T any](v T) *T {
	return &v
}

func mgrService() api.Service {
	var s api.Service
	s.Name = "rook-ceph-mgr-dashboard"
	s.Namespace = testNamespace
	s.Spec.Selector = map[string]string{"app": "rook-ceph-mgr", "mgr_role": "active"}

	return s
}

func dashboardRoute() api.HTTPRoute {
	var r api.HTTPRoute
	r.Name = "rook-ceph-dashboard"
	r.Namespace = testNamespace
	r.Spec.Rules = []gatewayapiv1.HTTPRouteRule{{
		BackendRefs: []gatewayapiv1.HTTPBackendRef{{
			BackendRef: gatewayapiv1.BackendRef{
				BackendObjectReference: gatewayapiv1.BackendObjectReference{Name: "rook-ceph-mgr-dashboard"},
			},
		}},
	}}

	return r
}

func TestIngressFinder_ActiveStandbyPair(t *testing.T) {
	tests := []struct {
		name           string
		templateLabels map[string]string
		pods           []api.Pod
		wantA, wantB   bool
	}{
		{
			// Role label only on the running pods (Rook >= v1.21.5): exactly
			// the active mgr matches. Template matching found neither.
			name:  "role label on pods only",
			pods:  []api.Pod{mgrPod("a", "active"), mgrPod("b", "standby")},
			wantA: true,
		},
		{
			// Role label also in both templates (older Rook): template
			// matching found both and rendered the app twice.
			name:           "role label in templates and pods",
			templateLabels: map[string]string{"mgr_role": "active"},
			pods:           []api.Pod{mgrPod("a", "standby"), mgrPod("b", "active")},
			wantB:          true,
		},
		{
			// Without pods (none running, or no pods permission), fall back
			// to the template labels as before.
			name:           "no pods falls back to template labels",
			templateLabels: map[string]string{"mgr_role": "active"},
			wantA:          true,
			wantB:          true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := mgrDeployment("a", tt.templateLabels)
			b := mgrDeployment("b", tt.templateLabels)

			find := makeIngressFinder(
				WorkloadSlice{a, b},
				[]api.Service{mgrService()},
				nil,
				[]api.HTTPRoute{dashboardRoute()},
				tt.pods,
			)

			if _, _, got := find(a); got != tt.wantA {
				t.Errorf("mgr-a matched = %v, want %v", got, tt.wantA)
			}
			if _, _, got := find(b); got != tt.wantB {
				t.Errorf("mgr-b matched = %v, want %v", got, tt.wantB)
			}
		})
	}
}

func TestPodLabelFinder_IgnoresTerminatingForeignAndUnownedPods(t *testing.T) {
	a := mgrDeployment("a", nil)

	terminating := mgrPod("a", "active")
	now := api.Time{Time: time.Now()}
	terminating.DeletionTimestamp = &now

	otherNamespace := mgrPod("a", "active")
	otherNamespace.Namespace = "elsewhere"

	unowned := mgrPod("a", "active")
	unowned.OwnerReferences = nil

	otherWorkload := mgrPod("b", "active")

	got := makePodLabelFinder([]api.Pod{terminating, otherNamespace, otherWorkload, unowned})(a)

	if len(got) != 1 || got[0]["ceph_daemon_id"] != "a" || got[0]["mgr_role"] != "" {
		t.Fatalf("got %v, want only mgr-a's template labels", got)
	}
}

func TestPodLabelFinder_OverlappingSelectors(t *testing.T) {
	// A Deployment selecting app=foo must not borrow the pods of a
	// StatefulSet whose pods also carry app=foo.
	var d api.Deployment
	d.Name = "foo"
	d.Namespace = testNamespace
	d.Spec.Selector = &api.LabelSelector{MatchLabels: map[string]string{"app": "foo"}}
	d.Spec.Template.Labels = map[string]string{"app": "foo"}
	web := &deployment{d}

	var db api.Pod
	db.Name = "foo-db-0"
	db.Namespace = testNamespace
	db.Labels = map[string]string{"app": "foo", "component": "db"}
	db.OwnerReferences = []api.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "foo-db", Controller: ptr(true)}}

	var service api.Service
	service.Name = "foo-db"
	service.Namespace = testNamespace
	service.Spec.Selector = map[string]string{"app": "foo", "component": "db"}

	if isServiceForWorkload(service, web, makePodLabelFinder([]api.Pod{db})(web)) {
		t.Fatal("deployment matched the statefulset's service through its pods")
	}
}

func TestIsServiceForWorkload_OtherNamespace(t *testing.T) {
	a := mgrDeployment("a", nil)
	service := mgrService()
	service.Namespace = "elsewhere"

	if isServiceForWorkload(service, a, []api.LabelSet{mgrPod("a", "active").Labels}) {
		t.Fatal("matched a service in another namespace")
	}
}

// rolePod is a pod of the named owner that carries role=active only on the
// running pod, not in the template.
func rolePod(ownerKind, ownerName string) api.Pod {
	var p api.Pod
	p.Name = ownerName + "-0"
	p.Namespace = testNamespace
	p.Labels = map[string]string{"app": ownerName, "role": "active"}
	p.OwnerReferences = []api.OwnerReference{{APIVersion: "apps/v1", Kind: ownerKind, Name: ownerName, Controller: ptr(true)}}

	return p
}

func roleService(app string) api.Service {
	var s api.Service
	s.Name = app
	s.Namespace = testNamespace
	s.Spec.Selector = map[string]string{"app": app, "role": "active"}

	return s
}

func TestPodLabelFinder_StatefulSetAndDaemonSetPods(t *testing.T) {
	var s api.StatefulSet
	s.Name = "db"
	s.Namespace = testNamespace
	s.Spec.Template.Labels = map[string]string{"app": "db"}

	var d api.DaemonSet
	d.Name = "agent"
	d.Namespace = testNamespace
	d.Spec.Template.Labels = map[string]string{"app": "agent"}

	find := makePodLabelFinder([]api.Pod{rolePod("StatefulSet", "db"), rolePod("DaemonSet", "agent")})

	for _, w := range []Workload{&statefulSet{s}, &daemonSet{d}} {
		if !isServiceForWorkload(roleService(w.GetName()), w, find(w)) {
			t.Errorf("%s: service on a pod-only label did not match", w.GetName())
		}
	}
}

func TestPodOwnerWorkloadKey_IgnoresNonControllerAndForeignOwners(t *testing.T) {
	tests := map[string]func(*api.Pod){
		"controller nil":    func(p *api.Pod) { p.OwnerReferences[0].Controller = nil },
		"controller false":  func(p *api.Pod) { p.OwnerReferences[0].Controller = ptr(false) },
		"other api version": func(p *api.Pod) { p.OwnerReferences[0].APIVersion = "apps.kruise.io/v1beta1" },
		"replicaset name without hash": func(p *api.Pod) {
			p.OwnerReferences[0].Name = "rook-ceph-mgr-a"
		},
		"no pod-template-hash label": func(p *api.Pod) { delete(p.Labels, "pod-template-hash") },
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			pod := mgrPod("a", "active")
			mutate(&pod)

			if owner, ok := podOwnerWorkloadKey(pod); ok {
				t.Fatalf("attributed to %+v, want no owner", owner)
			}
		})
	}

	want := WorkloadKey{Kind: WorkloadKindDeployment, Namespace: testNamespace, Name: "rook-ceph-mgr-a"}
	if owner, ok := podOwnerWorkloadKey(mgrPod("a", "active")); !ok || owner != want {
		t.Fatalf("got %+v, %v; want %+v", owner, ok, want)
	}
}
