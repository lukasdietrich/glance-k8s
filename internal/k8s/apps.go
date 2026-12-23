package k8s

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
	"github.com/samber/lo"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/lukasdietrich/glance-k8s/internal/k8s/api"
)

const (
	aName        = "glance/name"
	aIcon        = "glance/icon"
	aUrl         = "glance/url"
	aSameTab     = "glance/same-tab"
	aDescription = "glance/description"
	aId          = "glance/id"
	aParent      = "glance/parent"
)

type AppSlice []*App

func (a AppSlice) Len() int {
	return len(a)
}

func (a AppSlice) Less(i, j int) bool {
	iName, jName := a[i].Name(), a[j].Name()
	return strings.ToLower(iName) < strings.ToLower(jName)
}

func (a AppSlice) Swap(i int, j int) {
	a[i], a[j] = a[j], a[i]
}

type App struct {
	Annotations  map[string]string
	Ingress      *api.Ingress
	HTTPRoute    *api.HTTPRoute
	Workload     Workload
	Dependencies WorkloadSlice
}

func (a *App) Name() string {
	if title, ok := a.Annotations[aName]; ok {
		return title
	}

	return cases.Title(language.English).String(a.Workload.GetName())
}

func (a *App) Icon() string {
	if icon, ok := a.Annotations[aIcon]; ok {
		return icon
	}

	return "di:kubernetes"
}

func (a *App) Url() string {
	if url, ok := a.Annotations[aUrl]; ok {
		return url
	}

	if a.Ingress != nil {
		url := buildIngressUrl(a.Ingress)
		return url.String()
	}

	if a.HTTPRoute != nil {
		url := buildHTTPRouteUrl(a.HTTPRoute)
		return url.String()
	}

	return ""
}

func buildIngressUrl(ingress *api.Ingress) url.URL {
	host, path := ingressHostPath(ingress)

	return url.URL{
		Scheme: ingressScheme(ingress),
		Host:   host,
		Path:   path,
	}
}

func buildHTTPRouteUrl(httpRoute *api.HTTPRoute) url.URL {
	host, path := httpRouteHostPath(httpRoute)

	return url.URL{
		Scheme: httpRouteScheme(httpRoute),
		Host:   host,
		Path:   path,
	}
}

func ingressScheme(ingress *api.Ingress) string {
	if len(ingress.Spec.TLS) > 0 {
		return "https"
	}

	return "http"
}

func ingressHostPath(ingress *api.Ingress) (host, path string) {
	if rules := ingress.Spec.Rules; len(rules) > 0 {
		rule := rules[0]

		if http := rule.HTTP; http != nil {
			if paths := http.Paths; len(paths) > 0 {
				shortestPath := lo.MinBy(paths, func(a, b api.HTTPIngressPath) bool {
					return len(a.Path) < len(b.Path)
				})

				return rule.Host, shortestPath.Path
			}
		}
	}

	return "", ""
}

func httpRouteScheme(*api.HTTPRoute) string {
	// HTTPRoute typically uses https if attached to a secure Gateway
	// For now, default to https - could be enhanced to check parent Gateway
	return "https"
}

func httpRouteHostPath(httpRoute *api.HTTPRoute) (host, path string) {
	if len(httpRoute.Spec.Hostnames) > 0 {
		host = string(httpRoute.Spec.Hostnames[0])
	}

	if len(httpRoute.Spec.Rules) > 0 {
		rule := httpRoute.Spec.Rules[0]
		if len(rule.Matches) > 0 {
			match := rule.Matches[0]
			if match.Path != nil {
				path = *match.Path.Value
			}
		}
	}

	return host, path
}

func (a *App) SameTab() bool {
	return a.Annotations[aSameTab] == "true"
}

func (a *App) Description() string {
	return a.Annotations[aDescription]
}

func (a *App) Ready() bool {
	if !a.Workload.GetStatus().Ready() {
		return false
	}

	for _, dependency := range a.Dependencies {
		if !dependency.GetStatus().Ready() {
			return false
		}
	}

	return true
}

type AppsOptions struct {
	HidePattern []string
	ShowIf      []string
}

func (c *Cluster) Apps(ctx context.Context, opts AppsOptions) (AppSlice, error) {
	workloads, err := c.workloads(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not fetch workloads: %w", err)
	}

	services, err := c.client.Services(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not fetch services: %w", err)
	}

	ingresses, err := c.client.Ingresses(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not fetch ingresses: %w", err)
	}

	httpRoutes, err := c.client.HTTPRoutes(ctx)
	if err != nil {
		slog.Warn("could not fetch httpRoutes", slog.Any("err", err))
	}

	// Pods are optional: without them (e.g. RBAC from an older chart) services
	// are matched against the workloads' pod template labels instead.
	pods, err := c.client.Pods(ctx)
	if err != nil {
		slog.Warn("could not fetch pods, matching services by pod template labels", slog.Any("err", err))
	}

	findIngress := makeIngressFinder(workloads, services, ingresses, httpRoutes, pods)

	apps := groupApps(workloads)
	for _, app := range apps {
		sort.Stable(app.Dependencies)

		if app.Workload == nil && len(app.Dependencies) > 0 {
			app.Workload = app.Dependencies[0]
			app.Dependencies = app.Dependencies[1:]

			slog.Debug("app does not have a defined parent workload. promoting first dependency",
				slog.Group("workload",
					slog.String("namespace", app.Workload.GetNamespace()),
					slog.String("name", app.Workload.GetName()),
				),
			)
		}

		app.Annotations = app.Workload.GetAnnotations()

		if ingress, httpRoute, ok := findIngress(append(WorkloadSlice{app.Workload}, app.Dependencies...)...); ok {
			app.Ingress = ingress
			app.HTTPRoute = httpRoute

			if ingress != nil {
				app.Annotations = lo.Assign(app.Annotations, ingress.GetAnnotations())
			}
			if httpRoute != nil {
				app.Annotations = lo.Assign(app.Annotations, httpRoute.GetAnnotations())
			}
		}
	}

	if apps, err = filterApps(apps, opts); err != nil {
		return nil, fmt.Errorf("could not filter apps: %w", err)
	}

	sort.Stable(apps)
	return apps, nil
}

func filterApps(apps AppSlice, opts AppsOptions) (AppSlice, error) {
	if len(opts.HidePattern) == 0 && len(opts.ShowIf) == 0 {
		return apps, nil
	}

	hidePatternFilter, err := buildHidePatternFilterFunc(opts.HidePattern)
	if err != nil {
		return nil, fmt.Errorf("could not build hide-pattern filter: %w", err)
	}

	showIfFilter, err := buildShowIfFilterFunc(opts.ShowIf)
	if err != nil {
		return nil, fmt.Errorf("could not build show-if filter: %w", err)
	}

	filter := func(app *App, _ int) bool {
		return hidePatternFilter(app) && showIfFilter(app)
	}

	return lo.Filter(apps, filter), nil
}

func buildHidePatternFilterFunc(patterns []string) (func(*App) bool, error) {
	if len(patterns) > 0 {
		slog.Warn("hide-pattern is deprecated, use show-if instead")
	}

	hidePatterns := make([]*regexp.Regexp, len(patterns))
	for i, pattern := range patterns {
		if re, err := regexp.Compile(pattern); err != nil {
			return nil, err
		} else {
			hidePatterns[i] = re
		}
	}

	filterFunc := func(app *App) bool {
		fullname := resourceFullname(app.Workload)
		for _, hidePattern := range hidePatterns {
			if hidePattern.MatchString(fullname) {
				return false
			}
		}

		return true
	}

	return filterFunc, nil
}

func buildShowIfFilterFunc(expressions []string) (func(*App) bool, error) {
	programs := make([]*vm.Program, len(expressions))
	for i, expression := range expressions {
		program, err := expr.Compile(expression, expr.AsBool(), expr.WarnOnAny())
		if err != nil {
			return nil, err
		}

		programs[i] = program
	}

	filterFunc := func(app *App) bool {
		env := struct {
			Name        string            `expr:"name"`
			Namespace   string            `expr:"namespace"`
			Annotations map[string]string `expr:"annotations"`
		}{
			Name:        app.Workload.GetName(),
			Namespace:   app.Workload.GetNamespace(),
			Annotations: app.Annotations,
		}

		for _, program := range programs {
			output, err := expr.Run(program, &env)
			if err != nil {
				slog.Error("could not evaluate expression", slog.Any("err", err))
				return false
			}

			if !output.(bool) {
				return false
			}
		}

		return true
	}

	return filterFunc, nil
}

func groupApps(workloads WorkloadSlice) AppSlice {
	var apps AppSlice
	mappedApps := make(map[string]*App)

	slog.Debug("grouping workloads",
		slog.Int("workloads", len(workloads)),
	)

	for _, workload := range workloads {
		annotations := workload.GetAnnotations()

		if id, ok := annotations[aId]; ok {
			slog.Debug("workload is parent of group",
				slog.String("namespace", workload.GetNamespace()),
				slog.String("name", workload.GetName()),
				slog.String("id", id),
			)

			if app, ok := mappedApps[id]; ok {
				app.Workload = workload
			} else {
				mappedApps[id] = &App{Workload: workload}
			}
		} else if parent, ok := annotations[aParent]; ok {
			slog.Debug("workload is dependency of group",
				slog.String("namespace", workload.GetNamespace()),
				slog.String("name", workload.GetName()),
				slog.String("parent", parent),
			)

			if app, ok := mappedApps[parent]; ok {
				app.Dependencies = append(app.Dependencies, workload)
			} else {
				mappedApps[parent] = &App{Dependencies: WorkloadSlice{workload}}
			}
		} else {
			slog.Debug("workload is not part of a group",
				slog.String("namespace", workload.GetNamespace()),
				slog.String("name", workload.GetName()),
			)

			apps = append(apps, &App{Workload: workload})
		}
	}

	apps = append(apps, lo.Values(mappedApps)...)
	slog.Debug("grouped apps",
		slog.Int("workloads", len(workloads)),
		slog.Int("apps", len(apps)),
	)

	return apps
}

type ingressFinderFunc func(workload ...Workload) (*api.Ingress, *api.HTTPRoute, bool)

func makeIngressFinder(workloads WorkloadSlice, services []api.Service, ingresses []api.Ingress, httpRoutes []api.HTTPRoute, pods []api.Pod) ingressFinderFunc {
	podLabels := makePodLabelFinder(pods)

	serviceToIngressMap := make(map[string]api.Ingress)
	serviceToHTTPRouteMap := make(map[string]api.HTTPRoute)
	workloadToIngressMap := make(map[string]api.Ingress)
	workloadToHTTPRouteMap := make(map[string]api.HTTPRoute)

	for _, service := range services {
		for _, ingress := range ingresses {
			if isIngressForService(ingress, service) {
				slog.Debug("found ingress for service",
					slog.Group("ingress",
						slog.String("namespace", ingress.GetNamespace()),
						slog.String("name", ingress.GetName()),
					),
					slog.Group("service",
						slog.String("namespace", service.GetNamespace()),
						slog.String("name", service.GetName()),
					),
				)

				serviceToIngressMap[resourceFullname(&service)] = ingress
			}
		}
	}

	for _, service := range services {
		for _, httpRoute := range httpRoutes {
			if isHTTPRouteForService(httpRoute, service) {
				slog.Debug("found httpRoute for service",
					slog.Group("httpRoute",
						slog.String("namespace", httpRoute.GetNamespace()),
						slog.String("name", httpRoute.GetName()),
					),
					slog.Group("service",
						slog.String("namespace", service.GetNamespace()),
						slog.String("name", service.GetName()),
					),
				)

				serviceToHTTPRouteMap[resourceFullname(&service)] = httpRoute
			}
		}
	}

	for _, workload := range workloads {
		labelSets := podLabels(workload)

		for _, service := range services {
			if isServiceForWorkload(service, workload, labelSets) {
				slog.Debug("found service for workload",
					slog.Group("service",
						slog.String("namespace", service.GetNamespace()),
						slog.String("name", service.GetName()),
					),
					slog.Group("workload",
						slog.String("namespace", workload.GetNamespace()),
						slog.String("name", workload.GetName()),
					),
				)

				if ingress, ok := serviceToIngressMap[resourceFullname(&service)]; ok {
					slog.Debug("found ingress for workload",
						slog.Group("ingress",
							slog.String("namespace", ingress.GetNamespace()),
							slog.String("name", ingress.GetName()),
						),
						slog.Group("workload",
							slog.String("namespace", workload.GetNamespace()),
							slog.String("name", workload.GetName()),
						),
					)

					workloadToIngressMap[resourceFullname(workload)] = ingress
				}

				if httproute, ok := serviceToHTTPRouteMap[resourceFullname(&service)]; ok {
					slog.Debug("found httproute for workload",
						slog.Group("httproute",
							slog.String("namespace", httproute.GetNamespace()),
							slog.String("name", httproute.GetName()),
						),
						slog.Group("workload",
							slog.String("namespace", workload.GetNamespace()),
							slog.String("name", workload.GetName()),
						),
					)

					workloadToHTTPRouteMap[resourceFullname(workload)] = httproute
				}
			}
		}
	}

	return func(workloads ...Workload) (*api.Ingress, *api.HTTPRoute, bool) {
		for _, workload := range workloads {
			if ingress, ok := workloadToIngressMap[resourceFullname(workload)]; ok {
				return &ingress, nil, true
			}

			if httpRoute, ok := workloadToHTTPRouteMap[resourceFullname(workload)]; ok {
				return nil, &httpRoute, true
			}
		}

		return nil, nil, false
	}
}

func resourceFullname(resource interface {
	GetNamespace() string
	GetName() string
}) string {
	return fmt.Sprintf("%s/%s", resource.GetNamespace(), resource.GetName())
}

// podLabelFinderFunc returns the label sets a service selector is evaluated
// against for a workload.
type podLabelFinderFunc func(workload Workload) []api.LabelSet

// makePodLabelFinder resolves a workload to the labels of its live pods.
// Kubernetes selects service endpoints by live pod labels too. Pod labels can differ
// from the pod template (an operator or leader election relabels the running
// pod, e.g. Rook's mgr_role=active|standby). Pods are attributed by their
// controller owner reference, not by the workload's selector, so overlapping
// selectors can't borrow another workload's pods. A workload without pods
// (scaled to zero, or pods unavailable) falls back to its pod template labels.
func makePodLabelFinder(pods []api.Pod) podLabelFinderFunc {
	podsByOwner := make(map[WorkloadKey][]api.LabelSet)

	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			continue
		}

		if owner, ok := podOwnerWorkloadKey(pod); ok {
			podsByOwner[owner] = append(podsByOwner[owner], pod.Labels)
		}
	}

	return func(workload Workload) []api.LabelSet {
		if labelSets, ok := podsByOwner[workload.GetWorkloadKey()]; ok {
			return labelSets
		}

		return []api.LabelSet{workload.GetSpec().Template.Labels}
	}
}

// podOwnerWorkloadKey returns the workload key (see Workload.GetWorkloadKey)
// of the pod's controller. StatefulSet and DaemonSet pods name their workload
// directly. Deployment pods name their ReplicaSet, "<deployment>-<pod-template-hash>";
// only the ReplicaSet's own owner reference names the Deployment, so the
// Deployment name is the ReplicaSet name minus the pod's pod-template-hash.
// Only apps/v1 owners count: custom resources may reuse these kind names.
func podOwnerWorkloadKey(pod api.Pod) (WorkloadKey, bool) {
	for _, ref := range pod.OwnerReferences {
		if ref.Controller == nil || !*ref.Controller || ref.APIVersion != "apps/v1" {
			continue
		}

		switch ref.Kind {
		case WorkloadKindStatefulSet, WorkloadKindDaemonSet:
			return WorkloadKey{
				Kind:      WorkloadKind(ref.Kind),
				Namespace: pod.Namespace,
				Name:      ref.Name,
			}, true

		case "ReplicaSet":
			// Object names can't end in "-", so a missing hash never matches.
			if name, ok := strings.CutSuffix(ref.Name, "-"+pod.Labels["pod-template-hash"]); ok {
				return WorkloadKey{
					Kind:      WorkloadKindDeployment,
					Namespace: pod.Namespace,
					Name:      name,
				}, true
			}
		}
	}

	return WorkloadKey{}, false
}

// isServiceForWorkload reports whether the service selects any of the given
// label sets of the workload (see makePodLabelFinder).
func isServiceForWorkload(service api.Service, workload Workload, labelSets []api.LabelSet) bool {
	if service.GetNamespace() != workload.GetNamespace() {
		return false
	}

	selector := api.SelectorFromSet(service.Spec.Selector)

	for _, set := range labelSets {
		if selector.Matches(set) {
			return true
		}
	}

	return false
}

func isIngressForService(ingress api.Ingress, service api.Service) bool {
	if ingress.GetNamespace() != service.GetNamespace() {
		return false
	}

	if ingress.Spec.DefaultBackend != nil && ingress.Spec.DefaultBackend.Service.Name == service.Name {
		return true
	}

	for _, rule := range ingress.Spec.Rules {
		if rule.HTTP != nil {
			for _, path := range rule.HTTP.Paths {
				if path.Backend.Service.Name == service.Name {
					return true
				}
			}
		}
	}

	return false
}

func isHTTPRouteForService(httpRoute api.HTTPRoute, service api.Service) bool {
	if httpRoute.GetNamespace() != service.GetNamespace() {
		return false
	}

	for _, rules := range httpRoute.Spec.Rules {
		for _, backendRef := range rules.BackendRefs {
			if string(backendRef.Name) == service.Name {
				return true
			}
		}
	}

	return false
}
