// Package problem is the registry of problem codes: every code the engine
// can report, with its severity and what it means. Codes are stable; the
// engine reference documents them from this registry.
package problem

import (
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
)

// Code is a stable problem code.
type Code string

// Info is what the registry knows about a code.
type Info struct {
	Code     Code
	Severity evidence.Severity
	// Summary says, in one line, what the problem means.
	Summary string
}

// The problem codes.
const (
	// The config file.
	ConfigSyntax        Code = "config_syntax"
	ConfigKey           Code = "config_key"
	ConfigVersion       Code = "config_version"
	SurfaceType         Code = "surface_type"
	SurfaceInvalid      Code = "surface_invalid"
	BindingInvalid      Code = "binding_invalid"
	BindingUndeclared   Code = "binding_undeclared"
	DefaultEnvironment  Code = "default_environment"
	SecretReference     Code = "secret_reference"
	SecretUndeclared    Code = "secret_undeclared"
	EndpointPlaceholder Code = "endpoint_placeholder"

	// Python constructs Starlark lacks.
	PythonFString   Code = "python_fstring"
	PythonWith      Code = "python_with"
	PythonTry       Code = "python_try"
	PythonClass     Code = "python_class"
	PythonImport    Code = "python_import"
	PythonDecorator Code = "python_decorator"
	PythonAssert    Code = "python_assert"
	PythonRaise     Code = "python_raise"
	PythonGlobal    Code = "python_global"
	PythonDel       Code = "python_del"
	PythonYield     Code = "python_yield"
	PythonAsync     Code = "python_async"
	PythonIs        Code = "python_is"
	PythonWalrus    Code = "python_walrus"
	SyntaxError     Code = "syntax_error"

	// Starlark features the flow dialect turns off, and other code the
	// resolver rejects.
	DialectWhile           Code = "dialect_while"
	DialectRecursion       Code = "dialect_recursion"
	DialectTopLevelControl Code = "dialect_top_level_control"
	DialectGlobalReassign  Code = "dialect_global_reassign"
	UndefinedName          Code = "undefined_name"
	InvalidCode            Code = "invalid_code"

	// Flow structure.
	MissingDocstring  Code = "missing_docstring"
	UnknownDocSection Code = "unknown_doc_section"
	MissingVerify     Code = "missing_verify"
	ReservedFunction  Code = "reserved_function"
	BadPhaseParams    Code = "bad_phase_params"
	DataInSetup       Code = "data_in_setup"
	UndeclaredSurface Code = "undeclared_surface"
	DataSurface       Code = "data_surface"
	SecretsSurface    Code = "secrets_surface"
	UIDPrefix         Code = "uid_prefix"
	FlowcodeCollision Code = "flowcode_collision"
	FlowUnreadable    Code = "flow_unreadable"

	// The flow header.
	HeaderRepeated   Code = "header_repeated"
	HeaderNested     Code = "header_nested"
	HeaderArgs       Code = "header_args"
	HeaderTimeout    Code = "header_timeout"
	HeaderTags       Code = "header_tags"
	HeaderNotLiteral Code = "header_not_literal"
	HeaderAssigned   Code = "header_assigned"

	// Helpers a flow loads.
	HelperPath      Code = "helper_path"
	HelperMissing   Code = "helper_missing"
	HelperName      Code = "helper_name"
	HelperDocstring Code = "helper_docstring"
	HelperCycle     Code = "helper_cycle"

	// Resources a flow or helper names with resource().
	ResourcePath    Code = "resource_path"
	ResourceMissing Code = "resource_missing"

	// Use of surfaces, checked against their surface types' schemas.
	UnknownPrimitive Code = "unknown_primitive"
	UnknownParam     Code = "unknown_param"
	MissingParam     Code = "missing_param"
	TooManyArgs      Code = "too_many_args"
	ParamType        Code = "param_type"
	ParamValue       Code = "param_value"
	DuplicateParam   Code = "duplicate_param"
	UnknownAttribute Code = "unknown_attribute"
	SecretNotLiteral Code = "secret_not_literal"
	UnknownSecret    Code = "unknown_secret"

	// The selected environment, checked by check --env and pre-flight.
	NoEnvironment        Code = "no_environment"
	UnknownEnvironment   Code = "unknown_environment"
	UnboundSurface       Code = "unbound_surface"
	UnsetSecret          Code = "unset_secret"
	PrimitiveUnavailable Code = "primitive_unavailable"

	// The environment a run would use, which check without --env did not check.
	EnvironmentNotChecked Code = "environment_not_checked"

	// Secret references, resolved by pre-flight.
	SecretUnresolved Code = "secret_unresolved"
	SecretTooShort   Code = "secret_too_short"

	// Transports: tunnels, opened by pre-flight.
	K8sConfig        Code = "k8s_config"
	K8sCredentials   Code = "k8s_credentials"
	K8sForbidden     Code = "k8s_forbidden"
	K8sTarget        Code = "k8s_target"
	K8sTunnel        Code = "k8s_tunnel"
	TeleportTsh      Code = "teleport_tsh"
	TeleportSession  Code = "teleport_session"
	TeleportDatabase Code = "teleport_database"
	TeleportTunnel   Code = "teleport_tunnel"

	// Reachability, checked by pre-flight.
	SurfaceUnreachable Code = "surface_unreachable"

	// The committed Catalog, checked by pre-flight.
	CatalogStale Code = "catalog_stale"

	// Found while a flow runs.
	ImplicitStep Code = "implicit_step"

	// Lints: common guardrail breaches, flagged without blocking.
	URLLiteral               Code = "url_literal"
	ExecuteWithoutExpectRows Code = "execute_without_expect_rows"
	SecretLiteral            Code = "secret_literal"
	FailAsExpectation        Code = "fail_as_expectation"
)

// Short names for the severities, to keep the registry readable.
const (
	e = evidence.SeverityError
	w = evidence.SeverityWarning
	h = evidence.SeverityHint
)

// Registry lists every code, in the order the reference documents them.
var Registry = []Info{
	{ConfigSyntax, e, "the config file is missing, cannot be read or is not valid YAML"},
	{ConfigKey, e, "a config key is unknown, or holds a value of the wrong kind"},
	{ConfigVersion, e, "the config's version is missing or not one this engine supports"},
	{SurfaceType, e, "a surface declares no type or one the engine does not know, or the local config file changes its type"},
	{SurfaceInvalid, e, "a surface's declaration holds a key its type does not take, or a value of the wrong kind"},
	{BindingInvalid, e, "an environment's binding of a surface does not fit the surface's type, or sets its type"},
	{BindingUndeclared, e, "an environment binds a surface that is not declared under surfaces"},
	{DefaultEnvironment, e, "defaults.environment names no environment"},
	{SecretReference, e, "a config string holds a ${…} that does not close, names no source or an unknown one, or has no argument"},
	{EndpointPlaceholder, e, "a binding sets via but no endpoint field holds {endpoint}, or holds {endpoint} without via"},
	{SecretUndeclared, e, "an environment sets a secret that is not declared under secrets"},
	{PythonFString, e, "an f-string, which Starlark lacks; format with % or .format()"},
	{PythonWith, e, "a with statement, which Starlark lacks; register cleanup with ctx.defer"},
	{PythonTry, e, "try/except, which Starlark lacks; pass check=False and inspect the result"},
	{PythonClass, e, "a class, which Starlark lacks; use a dict or struct()"},
	{PythonImport, e, "an import, which Starlark lacks; use load()"},
	{PythonDecorator, e, "a decorator, which Starlark lacks; call the wrapping function explicitly"},
	{PythonAssert, e, "an assert statement, which Starlark lacks; use expect()"},
	{PythonRaise, e, "a raise statement, which Starlark lacks; use fail()"},
	{PythonGlobal, e, "a global or nonlocal statement, which Starlark lacks; return values instead"},
	{PythonDel, e, "a del statement, which Starlark lacks; use dict.pop() or list.remove()"},
	{PythonYield, e, "a generator, which Starlark lacks; build and return a list"},
	{PythonAsync, e, "async or await, which Starlark lacks; calls are synchronous, wait with poll()"},
	{PythonIs, e, "the is operator, which Starlark lacks; compare with == or !="},
	{PythonWalrus, e, "an assignment expression (:=), which Starlark lacks; assign on its own line"},
	{SyntaxError, e, "the file does not parse"},
	{DialectWhile, e, "a while loop, which flows cannot use; loop over range() or wait with poll()"},
	{DialectRecursion, e, "a function that calls itself, which flows cannot do; loop instead"},
	{DialectTopLevelControl, e, "an if or for at top level, which flows cannot use; move it into a function"},
	{DialectGlobalReassign, e, "a global assigned twice, which flows cannot do; use a new name"},
	{UndefinedName, e, "a name that is neither defined, loaded nor predeclared"},
	{InvalidCode, e, "code the Starlark resolver rejects"},
	{MissingDocstring, e, "the flow does not start with a docstring describing what it checks"},
	{UnknownDocSection, w, "a paragraph of the flow's docstring opens with a Word: heading other than Requirement, Pre-conditions, Test data or Notes"},
	{MissingVerify, e, "the flow defines no verify(ctx, ...) function"},
	{ReservedFunction, e, "a function named teardown or run, which flows do not have"},
	{BadPhaseParams, e, "setup or verify does not take ctx then plain surface names"},
	{DataInSetup, e, "setup takes data, which only verify receives"},
	{UndeclaredSurface, e, "a phase parameter names no surface declared in config"},
	{DataSurface, e, "a surface is named data, which is reserved for what setup returns"},
	{SecretsSurface, e, "a surface is named secrets, which is reserved for the secrets an environment sets"},
	{UIDPrefix, e, "a literal ctx.uid prefix that is not [a-z][a-z0-9]{0,11}"},
	{FlowcodeCollision, e, "two flows share a flowcode, so their uids would not map back to one flow"},
	{FlowUnreadable, e, "a selected flow file cannot be read"},
	{HeaderRepeated, e, "flow(...) is called more than once"},
	{HeaderNested, e, "flow(...) is called inside a function instead of at top level"},
	{HeaderArgs, e, "flow(...) has a positional or unknown argument"},
	{HeaderTimeout, e, "flow(timeout=) is not a positive duration"},
	{HeaderTags, e, "flow(tags=) is not a list of distinct non-empty strings without spaces or commas"},
	{HeaderNotLiteral, e, "a flow(...) argument is not a literal"},
	{HeaderAssigned, e, "flow = flow(...) hides the header; call flow(...) on its own line"},
	{HelperPath, e, "a load() target that is not @helpers/<file>.star, a clean path under .assay/helpers/ that stays there with symlinks resolved"},
	{HelperMissing, e, "a load() names a helper file that does not exist"},
	{HelperName, e, "a load() names something the helper does not define at top level, or a private name"},
	{HelperDocstring, e, "a public helper function, one whose name does not start with _, has no docstring"},
	{HelperCycle, e, "helpers load each other in a cycle"},
	{ResourcePath, e, "a literal resource() path that is not @resources/<path>, a clean path under .assay/resources/ that stays there with symlinks resolved"},
	{ResourceMissing, e, "a literal resource() path names no file under .assay/resources/"},
	{UnknownPrimitive, e, "a call or attribute names no primitive of the surface's type"},
	{UnknownParam, e, "a keyword argument names no parameter of the primitive or method"},
	{MissingParam, e, "a required parameter of the primitive or method is not passed"},
	{TooManyArgs, e, "more positional arguments than the primitive or method has parameters"},
	{ParamType, e, "a literal argument of a kind its parameter does not accept"},
	{ParamValue, e, "a literal argument whose value its parameter does not accept, such as a timeout that is not positive"},
	{DuplicateParam, e, "a parameter passed both positionally and by name"},
	{UnknownAttribute, e, "an attribute names no field or method of the result object"},
	{SecretNotLiteral, e, "ctx.secret takes a string literal, so the secrets a flow needs are known before it runs"},
	{UnknownSecret, e, "ctx.secret names no secret declared under secrets"},
	{NoEnvironment, e, "the config has environments, but the run selects none"},
	{UnknownEnvironment, e, "the selected environment is not in config"},
	{UnboundSurface, w, "the environment does not bind a surface the flow uses, so a run there skips the flow"},
	{UnsetSecret, w, "the environment does not set a secret the flow reads, so a run there skips the flow"},
	{PrimitiveUnavailable, e, "a primitive the flow calls cannot be used with the environment's binding, e.g. a write on a read-only one"},
	{EnvironmentNotChecked, h, "check ran without --env while ASSAY_ENV or defaults.environment names an environment, which it did not check"},
	{SecretUnresolved, e, "a ${env:}, ${cmd:} or ${file:} reference the run needs did not resolve: the variable is unset or empty, the command failed, printed nothing or timed out, or the file is missing or empty"},
	{SecretTooShort, w, "a secret or reference resolved to a value under 6 bytes, which redaction leaves in the evidence: so short a value would match ordinary text"},
	{K8sConfig, e, "a port-forward's kubeconfig cannot be loaded, or lacks the context its via names"},
	{K8sCredentials, e, "a port-forward's cluster credentials cannot be had, e.g. a credential plugin fails or needs a prompt without a TTY"},
	{K8sForbidden, e, "the cluster user may not get services, list pods, or get and create pods/portforward in the via's namespace"},
	{K8sTarget, e, "a via's target does not exist, has no Ready pod, or does not expose the port"},
	{K8sTunnel, e, "the cluster cannot be reached, or a port-forward does not come up"},
	{TeleportTsh, e, "a Teleport tunnel needs tsh, which is not on PATH"},
	{TeleportSession, e, "a Teleport tunnel needs a valid session: tsh status fails, or the session has expired"},
	{TeleportDatabase, e, "tsh db ls does not list the via's service, or the database does not allow its db_user"},
	{TeleportTunnel, e, "tsh proxy db exits, or does not accept connections within 15s"},
	{SurfaceUnreachable, e, "a surface the selected flows use could not be opened, or did not answer its reachability check"},
	{CatalogStale, w, "the committed .assay/CATALOG.md differs from what assay catalog would write now, so it misleads authors about what the repo offers"},
	{ImplicitStep, w, "verify does work before its first ctx.step"},
	{URLLiteral, w, "a string literal in a flow or helper holds a URL or a hostname, which belongs in an environment's binding"},
	{ExecuteWithoutExpectRows, w, "a SQL execute call without expect_rows=, so a write that touches the wrong number of rows is not rolled back"},
	{SecretLiteral, w, "a string literal looks like a secret (a token, a Bearer header or a high-entropy string): declare it under secrets and read it with ctx.secret"},
	{FailAsExpectation, w, "fail(msg) inside an if that compares values, which is an expectation: fail ends the flow with error, where a failed expect gives fail"},
}

var severities = func() map[Code]evidence.Severity {
	m := make(map[Code]evidence.Severity, len(Registry))
	for _, info := range Registry {
		m[info.Code] = info.Severity
	}
	return m
}()

// New gives a problem with code in file, at pos when it is valid. Its
// severity is the code's.
func New(code Code, file string, pos syntax.Position, msg, hint string) evidence.ProblemData {
	sev, ok := severities[code]
	if !ok {
		panic("problem: unregistered code " + string(code))
	}
	p := evidence.ProblemData{Code: string(code), Severity: sev, File: file, Message: msg, Hint: hint}
	if pos.IsValid() {
		p.Line, p.Col = pos.Line, pos.Col
	}
	return p
}
