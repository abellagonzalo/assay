package config

import (
	"errors"
	"fmt"

	"reflect"
	"slices"
	"strings"

	"github.com/abellagonzalo/assay/surface"
)

// Placeholder stands, in a binding's endpoint fields, for the local
// address of the tunnel its via opens.
const Placeholder = "{endpoint}"

// ViaK8sPortForward is the one kind of tunnel via names.
const ViaK8sPortForward = "k8s-port-forward"

// Via is a binding's tunnel: a Kubernetes port-forward to Port of Target,
// such as svc/orders-db or pod/orders-db-0, in Namespace. Context, if
// set, picks the kubeconfig context; otherwise the current one is used.
type Via struct {
	Context   string
	Namespace string
	Target    string
	Port      int
}

// EndpointKeys gives the config keys of t's endpoint fields: those tagged
// `assay:"<key>,endpoint"`, where {endpoint} may stand.
func EndpointKeys(t *surface.Type) []string {
	rt := reflect.TypeOf(t.Config)
	if rt == nil || rt.Kind() != reflect.Struct {
		return nil
	}
	var keys []string
	for i := range rt.NumField() {
		key, opts, _ := strings.Cut(rt.Field(i).Tag.Get("assay"), ",")
		if key != "" && rt.Field(i).Type.Kind() == reflect.String && slices.Contains(strings.Split(opts, ","), "endpoint") {
			keys = append(keys, key)
		}
	}
	return keys
}

// parseVia reads a binding's via: { k8s-port-forward: { context?,
// namespace, target, port } }, which takes literal values only.
func parseVia(raw any) (*Via, error) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) != 1 || m[ViaK8sPortForward] == nil {
		return nil, fmt.Errorf("want { %s: { namespace, target, port } }, got %v", ViaK8sPortForward, raw)
	}
	pf, ok := m[ViaK8sPortForward].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: want a mapping, got %v", ViaK8sPortForward, m[ViaK8sPortForward])
	}
	v := &Via{}
	var errs []error
	str := func(key string, to *string, required bool) {
		raw, present := pf[key]
		s, ok := raw.(string)
		switch {
		case !present && required:
			errs = append(errs, fmt.Errorf("%s is required", key))
		case !present:
		case !ok || s == "":
			errs = append(errs, fmt.Errorf("%s: want a non-empty string, got %v", key, raw))
		case strings.Contains(s, "${"):
			errs = append(errs, fmt.Errorf("%s: via takes literal values, not ${…} references", key))
		default:
			*to = s
		}
	}
	str("context", &v.Context, false)
	str("namespace", &v.Namespace, true)
	str("target", &v.Target, true)
	if v.Target != "" {
		if _, _, err := SplitTarget(v.Target); err != nil {
			errs = append(errs, fmt.Errorf("target: %w", err))
		}
	}
	switch port, ok := pf["port"].(int); {
	case pf["port"] == nil:
		errs = append(errs, errors.New("port is required"))
	case !ok || port < 1 || port > 65535:
		errs = append(errs, fmt.Errorf("port: want a port number from 1 to 65535, got %v", pf["port"]))
	default:
		v.Port = port
	}
	var unknown []string
	for k := range pf {
		if !slices.Contains([]string{"context", "namespace", "target", "port"}, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		errs = append(errs, fmt.Errorf("unknown keys %s; known keys are context, namespace, port, target", strings.Join(unknown, ", ")))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%s: %w", ViaK8sPortForward, err)
	}
	return v, nil
}

// SplitTarget splits a port-forward target into its kind, "pod" or
// "service", and its name. A bare name is a pod, as kubectl reads it.
func SplitTarget(target string) (kind, name string, err error) {
	kind, name, found := strings.Cut(target, "/")
	if !found {
		kind, name = "pod", target
	}
	switch kind {
	case "pod", "pods", "po":
		kind = "pod"
	case "svc", "service", "services":
		kind = "service"
	default:
		return "", "", fmt.Errorf("%q: want pod/<name> or svc/<name>", target)
	}
	if name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("%q: want pod/<name> or svc/<name>", target)
	}
	return kind, name, nil
}

// placeholderError is a binding whose endpoint fields and via disagree:
// via is set and no endpoint field holds {endpoint}, or the other way
// round.
type placeholderError struct {
	msg  string
	hint string
}

func (e *placeholderError) Error() string { return e.msg }

// checkPlaceholder says whether a binding's fields hold {endpoint} in an
// endpoint field exactly when it sets via.
func checkPlaceholder(t *surface.Type, fields map[string]any, via bool) error {
	keys := EndpointKeys(t)
	var holding []string
	for _, key := range keys {
		if s, ok := fields[key].(string); ok && strings.Contains(s, Placeholder) {
			holding = append(holding, key)
		}
	}
	switch {
	case via && len(holding) == 0:
		return &placeholderError{
			msg:  fmt.Sprintf("via is set, but %s does not hold %s, so the tunnel would go unused", orList(keys), Placeholder),
			hint: fmt.Sprintf("write %s where the tunnel's local address goes, e.g. %s", Placeholder, example(t.Name, keys[0])),
		}
	case !via && len(holding) > 0:
		return &placeholderError{
			msg:  fmt.Sprintf("%s holds %s, but via is not set, so nothing gives it a value", strings.Join(holding, " and "), Placeholder),
			hint: "set via: { " + ViaK8sPortForward + ": { namespace, target, port } }, or write the address itself",
		}
	}
	return nil
}

func orList(keys []string) string {
	return strings.Join(keys, " or ")
}

// example gives an endpoint field written with {endpoint}.
func example(typeName, key string) string {
	examples := map[string]string{"http": `base_url: "http://{endpoint}"`, "sql": `dsn: "postgres://user:pw@{endpoint}/db"`}
	if e, ok := examples[typeName]; ok {
		return e
	}
	return key + `: "{endpoint}"`
}
