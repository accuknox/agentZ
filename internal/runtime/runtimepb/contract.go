package runtimepb

import (
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// Method describes a runtime operation both sides were compiled with.
type Method struct {
	Service  string
	Contract uint32
	Bulk     bool
	Control  bool
}

var methods = sync.OnceValue(func() map[string]Method {
	methods := map[string]Method{}
	pkg := File_internal_runtime_runtimepb_contract_proto.Package()
	protoregistry.GlobalFiles.RangeFilesByPackage(pkg, func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			service := file.Services().Get(i)
			for j := range service.Methods().Len() {
				method := service.Methods().Get(j)
				methods["/"+string(service.FullName())+"/"+string(method.Name())] = Method{
					Service:  string(service.Name()),
					Contract: proto.GetExtension(service.Options(), E_Contract).(uint32),
					Bulk:     proto.GetExtension(method.Options(), E_Bulk).(bool),
					Control:  proto.GetExtension(method.Options(), E_Control).(bool),
				}
			}
		}
		return true
	})
	return methods
})

// Lookup finds an operation by its gRPC name, such as
// "/agentz.runtime.v1.Readiness/Check".
func Lookup(name string) (Method, bool) {
	method, ok := methods()[name]
	return method, ok
}

// Contracts returns the contract version of every compiled runtime service.
func Contracts() map[string]uint32 {
	contracts := map[string]uint32{}
	for _, method := range methods() {
		contracts[method.Service] = method.Contract
	}
	return contracts
}

// labels names each service for the people who use a cluster. A service's own
// name is a stable identifier and is never shown.
var labels = map[string]string{
	"AgentFiles":        "agent files",
	"AgentLifecycle":    "agents",
	"AgentSecrets":      "agent secrets",
	"Authorizations":    "provider sign-in",
	"Compute":           "compute history",
	"Conversations":     "chats",
	"Credentials":       "encrypted credentials",
	"Delegations":       "external model and MCP access",
	"Evaluations":       "workflow evaluations",
	"Guardrails":        "guardrails",
	"Inference":         "model providers",
	"Installations":     "cluster removal",
	"Interactive":       "live agent sessions",
	"MCPConnections":    "MCP servers",
	"Observations":      "Lens history",
	"Readiness":         "readiness checks",
	"Sandboxes":         "sandboxes",
	"StepExecution":     "step execution",
	"Skills":            "skills",
	"StepFiles":         "workflow files",
	"WorkflowResults":   "workflow results",
	"WorkflowSchedules": "workflow schedules",
	"Workflows":         "workflows",
	"Workspaces":        "workspaces",
}

// Label returns the display name of a service, or a plain phrase for one this
// build does not know.
func Label(service string) string {
	if label, ok := labels[service]; ok {
		return label
	}
	return "this feature"
}
