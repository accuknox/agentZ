package mcpconn

import (
	"context"
	_ "embed"
	"encoding/json"
	"slices"
	"strconv"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	ciliumapi "github.com/cilium/cilium/pkg/policy/api"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	sandboxcontroller "github.com/accuknox/agentz/internal/controller/sandbox"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

//go:embed inference_session.cel
var inferenceSession agw.CELExpression

//go:embed inference_turn.cel
var inferenceTurn agw.CELExpression

//go:embed inference_output.cel
var inferenceOutput agw.CELExpression

//go:embed mcp_session.cel
var mcpSession agw.CELExpression

//go:embed mcp_turn.cel
var mcpTurn agw.CELExpression

//go:embed mcp_call_id.cel
var mcpCallID agw.CELExpression

//go:embed mcp_error.cel
var mcpError agw.CELExpression

//go:embed delegation_filter.cel
var delegationFilter agw.CELExpression

const (
	delegationParametersAnnotation = "agentz.accuknox.com/delegation-parameters"
	// batchSizeEnv sizes the proxy's trace export batches. Delegation exports
	// full request content, so it sends one span per batch.
	batchSizeEnv = "OTEL_BSP_MAX_EXPORT_BATCH_SIZE"
)

type delegationParameters struct {
	Batch *corev1.EnvVar `json:"batch"`
}

func (r *ExtAuthRuntimeReconciler) reconcileDelegationRuntime(ctx context.Context, namespace *corev1.Namespace, placement agentzv1alpha1.Placement) error {
	ns := namespace.Name
	ownerRefs := []metav1.OwnerReference{
		*metav1.NewControllerRef(namespace, corev1.SchemeGroupVersion.WithKind("Namespace")),
	}
	routes := &gwv1.HTTPRouteList{}
	err := r.List(ctx, routes, client.InNamespace(ns))
	if err != nil {
		return err
	}
	delegated := slices.ContainsFunc(routes.Items, func(route gwv1.HTTPRoute) bool {
		_, delegated := route.Labels[authorization.DelegationLabel]
		return delegated
	})
	backend := &agw.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Name: "delegation-extauth", Namespace: ns},
	}
	switch {
	case delegated:
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, backend, func() error {
			backend.OwnerReferences = ownerRefs
			backend.Spec = agw.AgentgatewayBackendSpec{
				Static: &agw.StaticBackend{
					Host: "extauth." + ns + ".svc.cluster.local",
					Port: 18084,
				},
			}
			return nil
		})
	default:
		err = client.IgnoreNotFound(r.Delete(ctx, backend))
	}
	if err != nil {
		return err
	}
	proxyDeployment, err := sandboxcontroller.ProxyDeployment(placement)
	if err != nil {
		return err
	}
	gateways := []*gwv1.Gateway{inference.Gateway(ns), mcp.Gateway(ns)}
	for _, desired := range gateways {
		var needed, consumed bool
		for _, route := range routes.Items {
			attached := slices.ContainsFunc(route.Spec.ParentRefs, func(parent gwv1.ParentReference) bool {
				return parent.Name == gwv1.ObjectName(desired.Name)
			})
			if !attached {
				continue
			}
			consumed = true
			_, delegated := route.Labels[authorization.DelegationLabel]
			if delegated {
				needed = true
				break
			}
		}
		err := r.reconcileDelegationTracing(ctx, ns, desired.Name, needed, ownerRefs)
		if err != nil {
			return err
		}
		gateway := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: desired.Name, Namespace: ns}}
		err = r.Get(ctx, client.ObjectKeyFromObject(gateway), gateway)
		missing := apierrors.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		if !needed {
			err := r.removeDelegation(ctx, namespace, gateway, desired.Spec.Infrastructure.ParametersRef.Name, consumed, missing)
			if err != nil {
				return err
			}
			continue
		}
		parameters := &agw.AgentgatewayParameters{
			ObjectMeta: metav1.ObjectMeta{
				Name:      desired.Spec.Infrastructure.ParametersRef.Name,
				Namespace: ns,
			},
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, parameters, func() error {
			parameters.OwnerReferences = ownerRefs
			var original delegationParameters
			switch saved := parameters.Annotations[delegationParametersAnnotation]; saved {
			case "":
				index := slices.IndexFunc(parameters.Spec.Env, func(variable corev1.EnvVar) bool {
					return variable.Name == batchSizeEnv
				})
				if index >= 0 {
					original.Batch = parameters.Spec.Env[index].DeepCopy()
				}
			default:
				if err := json.Unmarshal([]byte(saved), &original); err != nil {
					return err
				}
			}
			encoded, err := json.Marshal(original)
			if err != nil {
				return err
			}
			if parameters.Annotations == nil {
				parameters.Annotations = map[string]string{}
			}
			parameters.Annotations[delegationParametersAnnotation] = string(encoded)
			if parameters.CreationTimestamp.IsZero() {
				parameters.Spec.Service = &agw.KubernetesResourceOverlay{
					Spec: &apiextensionsv1.JSON{
						Raw: []byte(`{"type":"ClusterIP"}`),
					},
				}
			}
			parameters.Spec.Resources = r.ProxyResources.DeepCopy()
			parameters.Spec.Deployment = proxyDeployment
			parameters.Spec.Env = slices.DeleteFunc(parameters.Spec.Env, func(variable corev1.EnvVar) bool {
				return variable.Name == batchSizeEnv
			})
			parameters.Spec.Env = append(parameters.Spec.Env, corev1.EnvVar{Name: batchSizeEnv, Value: "1"})
			return nil
		})
		if err != nil {
			return err
		}
		_, err = controllerutil.CreateOrPatch(ctx, r.Client, gateway, func() error {
			if gateway.CreationTimestamp.IsZero() {
				gateway.Spec = desired.Spec
			}
			gateway.OwnerReferences = ownerRefs
			gateway.Spec.Listeners = slices.DeleteFunc(gateway.Spec.Listeners, func(listener gwv1.Listener) bool {
				return listener.Name == "delegation"
			})
			gateway.Spec.Listeners = append(gateway.Spec.Listeners, gwv1.Listener{
				Name:     "delegation",
				Port:     8080,
				Protocol: gwv1.HTTPProtocolType,
			})
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// removeDelegation drops the delegation listener from a Gateway that no
// delegated route needs and restores the parameters it overrode.
func (r *ExtAuthRuntimeReconciler) removeDelegation(ctx context.Context, namespace *corev1.Namespace, gateway *gwv1.Gateway, parametersName string, consumed, missing bool) error {
	ns := namespace.Name
	// Sandbox reconciliation creates Gateways before their routes.
	// Only delete a Gateway adopted by the delegation controller.
	if !consumed && metav1.IsControlledBy(gateway, namespace) {
		if err := client.IgnoreNotFound(r.Delete(ctx, gateway)); err != nil {
			return err
		}
		parameters := &agw.AgentgatewayParameters{
			ObjectMeta: metav1.ObjectMeta{Name: parametersName, Namespace: ns},
		}
		return client.IgnoreNotFound(r.Delete(ctx, parameters))
	}
	if missing {
		return nil
	}
	parameters := &agw.AgentgatewayParameters{}
	err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: parametersName}, parameters)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil {
		patch := client.MergeFrom(parameters.DeepCopy())
		if saved := parameters.Annotations[delegationParametersAnnotation]; saved != "" {
			var original delegationParameters
			if err := json.Unmarshal([]byte(saved), &original); err != nil {
				return err
			}
			index := slices.IndexFunc(parameters.Spec.Env, func(variable corev1.EnvVar) bool {
				return variable.Name == batchSizeEnv && variable.Value == "1"
			})
			if index >= 0 {
				parameters.Spec.Env = slices.Delete(parameters.Spec.Env, index, index+1)
				if original.Batch != nil {
					parameters.Spec.Env = append(parameters.Spec.Env, *original.Batch)
				}
			}
			delete(parameters.Annotations, delegationParametersAnnotation)
		}
		if err := r.Patch(ctx, parameters, patch); err != nil {
			return err
		}
	}
	patch := client.MergeFrom(gateway.DeepCopy())
	gateway.Spec.Listeners = slices.DeleteFunc(gateway.Spec.Listeners, func(listener gwv1.Listener) bool {
		return listener.Name == "delegation"
	})
	return r.Patch(ctx, gateway, patch)
}

func (r *ExtAuthRuntimeReconciler) reconcileDelegationTracing(ctx context.Context, namespace, gateway string, needed bool, owners []metav1.OwnerReference) error {
	name := gateway + "-delegation-tracing"
	policy := &agw.AgentgatewayPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
	}
	backend := &agw.AgentgatewayBackend{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name + "-backend"},
	}
	network := &ciliumv2.CiliumNetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
	}
	if !needed {
		for _, object := range []client.Object{policy, backend, network} {
			if err := client.IgnoreNotFound(r.Delete(ctx, object)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := r.TraceBackend.Validate(); err != nil {
		return err
	}
	switch r.TraceBackend.Mode {
	case sandboxcontroller.TraceBackendModeStatic:
		_, err := controllerutil.CreateOrPatch(ctx, r.Client, backend, func() error {
			backend.OwnerReferences = owners
			backend.Spec = agw.AgentgatewayBackendSpec{
				Static: &agw.StaticBackend{Host: r.TraceBackend.Host, Port: r.TraceBackend.Port},
			}
			return nil
		})
		if err != nil {
			return err
		}
	case sandboxcontroller.TraceBackendModeService:
		if err := client.IgnoreNotFound(r.Delete(ctx, backend)); err != nil {
			return err
		}
	}
	fields := []string{
		"client_id",
		"app_name",
		"grant_id",
		"api_key_id",
		"user_id",
		"organization_id",
		"workspace_id",
		"resource_kind",
		"resource_namespace",
		"resource_name",
		"resource_uid",
		"target_id",
		"tenant_namespace",
	}
	attrs := make([]agw.AttributeAdd, 0, len(fields))
	for _, field := range fields {
		attrs = append(attrs, agw.AttributeAdd{
			Name:       "agentz." + field,
			Expression: agw.CELExpression("metadata.agentz_observability." + field),
		})
	}
	// Registration controls which native metadata is accepted as conversation identity.
	attrs = append(attrs, agw.AttributeAdd{
		Name:       "agentz.agent_kind",
		Expression: `default(metadata.agentz_observability.agent_kind, "")`,
	})
	if gateway == inference.GatewayName {
		attrs = append(attrs,
			agw.AttributeAdd{Name: "agentz.guardrails", Expression: "toJson(guardrails)"},
			agw.AttributeAdd{
				Name:       "agentz.guardrail_request",
				Expression: guardrails.RequestCaptureExpression,
			},
			agw.AttributeAdd{
				Name:       "agentz.guardrail_revision",
				Expression: `default(metadata.agentz_guardrail_revision, "")`,
			},
			agw.AttributeAdd{
				Name:       "session.id",
				Expression: inferenceSession,
			},
			agw.AttributeAdd{
				Name:       "agentz.turn_id",
				Expression: inferenceTurn,
			},
			// Form uploads are binary files of up to 32 MiB, not messages.
			agw.AttributeAdd{
				Name:       "llm.input_messages",
				Expression: `default(request.headers["content-type"], "").matches("(?i)^multipart/") ? null : string(request.body)`,
			},
			agw.AttributeAdd{
				Name:       "gen_ai.request.model",
				Expression: `default(llm.requestModel, json(request.body).model)`,
			},
			agw.AttributeAdd{Name: "llm.output_messages", Expression: inferenceOutput},
		)
	}
	if gateway == mcp.GatewayName {
		attrs = append(attrs,
			agw.AttributeAdd{Name: "session.id", Expression: mcpSession},
			agw.AttributeAdd{Name: "agentz.turn_id", Expression: mcpTurn},
			agw.AttributeAdd{Name: "gen_ai.tool.call.id", Expression: mcpCallID},
			agw.AttributeAdd{
				Name:       "tool.parameters",
				Expression: `toJson(default(mcp.tool.arguments, json(request.body).params.arguments))`,
			},
			agw.AttributeAdd{Name: "output.value", Expression: `toJson(mcp.tool.result)`},
			agw.AttributeAdd{Name: "tool.error", Expression: mcpError},
			agw.AttributeAdd{Name: "mcp.request.id", Expression: `json(request.body).id`},
			agw.AttributeAdd{
				Name:       "mcp.method.name",
				Expression: `default(mcp.methodName, json(request.body).method)`,
			},
			agw.AttributeAdd{
				Name:       "gen_ai.tool.name",
				Expression: `default(mcp.tool.name, json(request.body).params.name)`,
			},
		)
	}
	sample := agw.CELExpression(`true`)
	filter := delegationFilter
	bufferSize := resource.MustParse("32Mi")
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, policy, func() error {
		policy.OwnerReferences = owners
		policy.Spec = agw.AgentgatewayPolicySpec{
			TargetRefs: ctrlutil.GatewayTarget(gateway, new(int32(8080))),
			Frontend: &agw.Frontend{
				HTTP: &agw.FrontendHTTP{MaxBufferSize: &agw.ByteSize{Value: &bufferSize}},
				Tracing: &agw.Tracing{
					PolicyBackendEndpoint: agw.PolicyBackendEndpoint{
						BackendRef: r.TraceBackend.BackendRef(backend.Name),
					},
					Protocol:         agw.OTLPProtocolGrpc,
					RandomSampling:   &sample,
					ClientSampling:   &sample,
					ParentNotSampled: &sample,
					Filter:           &filter,
					Attributes:       &agw.LogTracingAttributes{Add: attrs},
					Resources: []agw.ResourceAdd{
						{
							Name:       "service.name",
							Expression: agw.CELExpression(strconv.Quote("agentz-oauth-gateway")),
						},
						{
							Name:       "service.namespace",
							Expression: agw.CELExpression(strconv.Quote(namespace)),
						},
					},
				},
			},
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.Client, network, func() error {
		network.OwnerReferences = owners
		network.Spec = &ciliumapi.Rule{
			EndpointSelector: networkpolicy.GatewayPods(gateway),
			Egress:           r.TraceBackend.Egress(),
		}
		return nil
	})
	return err
}
