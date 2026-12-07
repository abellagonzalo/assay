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

// The kinds of tunnel via names.
const (
	ViaK8sPortForward = "k8s-port-forward"
	ViaTeleportDB     = "teleport-db"
)

// Via is a binding's tunnel. Exactly one of its kinds is set.
type Via struct {
	K8sPortForward *K8sPortForward
	TeleportDB     *TeleportDB
}

// K8sPortForward is a Kubernetes port-forward to Port of Target, such as
// svc/orders-db or pod/orders-db-0, in Namespace. Context, if set, picks
// the kubeconfig context; otherwise the current one is used.
type K8sPortForward struct {
	Context   string
	Namespace string
	Target    string
	Port      int
}

// TeleportDB is a Teleport database tunnel to the database Service as
// DBUser, through tsh proxy db --tunnel. DBName, Proxy and Cluster, if
// set, pick the database name, the Teleport proxy and the cluster.
type TeleportDB struct {
	Service string
	DBUser  string
	DBName  string
	Proxy   string
	Cluster string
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

// parseVia reads a binding's via, which names one kind of tunnel and
// takes literal values only: { k8s-port-forward: { context?, namespace,
// target, port } } or { teleport-db: { service, db_user, db_name?,
// proxy?, cluster? } }.
func parseVia(raw any) (*Via, error) {
	want := fmt.Errorf("want { %s: { namespace, target, port } } or { %s: { service, db_user } }, got %v", ViaK8sPortForward, ViaTeleportDB, raw)
	m, ok := raw.(map[string]any)
	if !ok || len(m) != 1 {
		return nil, want
	}
	var kind string
	var body any
	for kind, body = range m {
	}
	if kind != ViaK8sPortForward && kind != ViaTeleportDB {
		return nil, want
	}
	fields, ok := body.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: want a mapping, got %v", kind, body)
	}
	via := &Via{}
	var err error
	if kind == ViaK8sPortForward {
		via.K8sPortForward, err = parseK8sPortForward(fields)
	} else {
		via.TeleportDB, err = parseTeleportDB(fields)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	return via, nil
}

// viaFields reads the fields of one kind of via, whose keys are known.
type viaFields struct {
	m     map[string]any
	known []string
	errs  []error
}

// str reads key into to, if present; required says whether it must be.
func (f *viaFields) str(key string, to *string, required bool) {
	raw, present := f.m[key]
	s, ok := raw.(string)
	switch {
	case !present && required:
		f.errs = append(f.errs, fmt.Errorf("%s is required", key))
	case !present:
	case !ok || s == "":
		f.errs = append(f.errs, fmt.Errorf("%s: want a non-empty string, got %v", key, raw))
	case strings.Contains(s, "${"):
		f.errs = append(f.errs, fmt.Errorf("%s: via takes literal values, not ${…} references", key))
	default:
		*to = s
	}
}

// err gives every problem found, unknown keys included.
func (f *viaFields) err() error {
	var unknown []string
	for k := range f.m {
		if !slices.Contains(f.known, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		known := slices.Sorted(slices.Values(f.known))
		f.errs = append(f.errs, fmt.Errorf("unknown keys %s; known keys are %s", strings.Join(unknown, ", "), strings.Join(known, ", ")))
	}
	return errors.Join(f.errs...)
}

func parseK8sPortForward(m map[string]any) (*K8sPortForward, error) {
	v := &K8sPortForward{}
	f := &viaFields{m: m, known: []string{"context", "namespace", "target", "port"}}
	f.str("context", &v.Context, false)
	f.str("namespace", &v.Namespace, true)
	f.str("target", &v.Target, true)
	if v.Target != "" {
		if _, _, err := SplitTarget(v.Target); err != nil {
			f.errs = append(f.errs, fmt.Errorf("target: %w", err))
		}
	}
	switch port, ok := m["port"].(int); {
	case m["port"] == nil:
		f.errs = append(f.errs, errors.New("port is required"))
	case !ok || port < 1 || port > 65535:
		f.errs = append(f.errs, fmt.Errorf("port: want a port number from 1 to 65535, got %v", m["port"]))
	default:
		v.Port = port
	}
	if err := f.err(); err != nil {
		return nil, err
	}
	return v, nil
}

func parseTeleportDB(m map[string]any) (*TeleportDB, error) {
	v := &TeleportDB{}
	f := &viaFields{m: m, known: []string{"service", "db_user", "db_name", "proxy", "cluster"}}
	f.str("service", &v.Service, true)
	f.str("db_user", &v.DBUser, true)
	f.str("db_name", &v.DBName, false)
	f.str("proxy", &v.Proxy, false)
	f.str("cluster", &v.Cluster, false)
	if err := f.err(); err != nil {
		return nil, err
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
			hint: "set via: { " + ViaK8sPortForward + ": { namespace, target, port } } or via: { " + ViaTeleportDB + ": { service, db_user } }, or write the address itself",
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
