// Package guardrails resolves and compiles the complete policy for an authenticated inference context.
package guardrails

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// RequestCaptureExpression retains complete, bounded requests for interventions.
//
//go:embed request_capture.cel
var RequestCaptureExpression agw.CELExpression

// ResolvedCheck identifies one check and its immutable connection configuration.
type ResolvedCheck struct {
	Policy     *api.GuardrailPolicy
	Check      api.GuardrailCheck
	Connection *api.GuardrailConnection
	Mandatory  bool
}

// Bundle contains the complete ordered native checks and their effective configuration revision.
type Bundle struct {
	Checks      []ResolvedCheck
	Guard       *agw.AIPromptGuard
	Revision    string
	Connections []*api.GuardrailConnection
}

// ErrCredentialsRequired means a connection cannot be used until it has credentials.
var ErrCredentialsRequired = errors.New("waiting for credentials")

// CheckCredentials reports whether spec can authenticate to its provider.
// Bedrock and Model Armor can use the cluster's own cloud identity.
func CheckCredentials(spec api.GuardrailConnectionSpec) error {
	if (spec.Provider == "AccuKnox" || spec.Provider == "OpenAI") && spec.SecretName == "" {
		return ErrCredentialsRequired
	}
	return nil
}

// ValidateConnection rejects unsupported transports and incomplete detector configuration.
// allowed is the rule of the cluster that will call the detector.
func ValidateConnection(spec api.GuardrailConnectionSpec, allowed networkpolicy.Destinations) error {
	if strings.TrimSpace(spec.DisplayName) == "" {
		return errors.New("provider display name is required")
	}
	if (spec.SecretName == "") != (spec.CredentialRevision == "") {
		return errors.New("guardrail credentials require both a secret name and a revision")
	}
	switch spec.Provider {
	case "AccuKnox", "Webhook":
		u, err := url.Parse(spec.Endpoint)
		// The endpoint receives prompts and the connection's credentials.
		valid := err == nil && u.Hostname() != ""
		if valid {
			valid = u.Scheme == "https" || u.Scheme == "http" && allowed.Private && networkpolicy.IsPrivateHost(u.Hostname())
		}
		if !valid || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("webhook endpoint must be an HTTPS URL without credentials, query, or fragment")
		}
		if u.Path != "" && u.Path != "/" {
			return errors.New("webhook endpoint must use its root path because guardrail requests are sent to /request and /response")
		}
		if err := allowed.CheckHost(u.Hostname()); err != nil {
			return fmt.Errorf("webhook endpoint host %w", err)
		}
		if _, err := networkpolicy.URLTarget(spec.Endpoint); err != nil {
			return fmt.Errorf("webhook endpoint %w", err)
		}
	case "Bedrock":
		if spec.Region == "" {
			return errors.New("region is required for Bedrock")
		}
		if spec.Endpoint != "" {
			return errors.New("custom Bedrock endpoints are not supported")
		}
	case "OpenAI", "ModelArmor":
		if spec.Endpoint != "" {
			return errors.New("custom endpoints are supported only for webhook providers")
		}
	default:
		return errors.New("unsupported guardrail provider")
	}
	return nil
}

// validatePolicy checks local rules before resolving scoped dependencies.
func validatePolicy(spec api.GuardrailPolicySpec) error {
	if strings.TrimSpace(spec.DisplayName) == "" || len(spec.Checks) == 0 {
		return errors.New("policy display name and at least one check are required")
	}
	if strings.ContainsRune(spec.DisplayName, 0) {
		return errors.New("policy display name cannot contain a null character")
	}
	ids := make(map[string]bool, len(spec.Checks))
	for _, check := range spec.Checks {
		if check.ID == "" || check.Name == "" || ids[check.ID] {
			return errors.New("check IDs must be nonempty and unique, and every check needs a name")
		}
		metadata := check.ID + check.Name + check.SafeExplanation + check.GuardrailID +
			check.GuardrailVersion + check.Template
		if strings.ContainsRune(metadata, 0) {
			return errors.New("check metadata cannot contain a null character")
		}
		ids[check.ID] = true
		if check.Phase != "input" && check.Phase != "output" {
			return fmt.Errorf("check %q has an invalid phase", check.Name)
		}
		if check.Mode != "enforce" && check.Mode != "audit" {
			return fmt.Errorf("check %q must select enforce or audit", check.Name)
		}
		if check.FailureMode != "closed" && check.FailureMode != "open" {
			return fmt.Errorf("check %q must select closed or open failure handling", check.Name)
		}
		if check.Action != "deny" && check.Action != "mask" {
			return fmt.Errorf("check %q must select deny or mask", check.Name)
		}
		if check.Connection != nil && check.Action == "mask" {
			return fmt.Errorf(
				"check %q cannot override a remote provider's masking decision, so configure masking in the provider and select deny to enforce its verdict",
				check.Name,
			)
		}
		if len(check.Scopes) == 0 {
			return fmt.Errorf("check %q needs a content scope", check.Name)
		}
		seen := make(map[string]bool, len(check.Scopes))
		for _, value := range check.Scopes {
			if seen[value] {
				return fmt.Errorf("check %q repeats a scope", check.Name)
			}
			seen[value] = true
			switch value {
			case "instructions", "conversation", "toolResults", "toolArguments":
			default:
				return fmt.Errorf("check %q has an unsupported content scope", check.Name)
			}
		}
		if (check.Regex == nil) == (check.Connection == nil) {
			return fmt.Errorf("check %q must select exactly one of regex or provider", check.Name)
		}
		if check.Regex != nil {
			if len(check.Regex.Patterns)+len(check.Regex.Builtins) == 0 {
				return fmt.Errorf("check %q needs a preset or regex pattern", check.Name)
			}
			builtins := make(map[string]bool, len(check.Regex.Builtins))
			for _, builtin := range check.Regex.Builtins {
				switch builtin {
				case "Email", "PhoneNumber", "Ssn", "CreditCard", "CaSin":
				default:
					return fmt.Errorf("check %q has an unsupported preset %q", check.Name, builtin)
				}
				if builtins[builtin] {
					return fmt.Errorf("check %q repeats preset %q", check.Name, builtin)
				}
				builtins[builtin] = true
			}
			for _, pattern := range check.Regex.Patterns {
				parsed, err := syntax.Parse(pattern, syntax.Perl)
				if err != nil {
					return fmt.Errorf("check %q has an invalid regular expression: %w", check.Name, err)
				}
				// Blocking streamed output requires bounded context. Audit
				// never blocks, and blocking a streamed mask match is best effort.
				if check.Phase != "output" || check.Mode != "enforce" || check.Action != "deny" {
					continue
				}
				width, bounded := boundedPatternWidth(parsed)
				if !bounded || width > 256 {
					return fmt.Errorf(
						"check %q requires whole-output regex context, so use a bounded pattern without anchors or use audit mode",
						check.Name,
					)
				}
			}
		}
		if check.Action == "mask" && slices.Contains(check.Scopes, "toolArguments") {
			return errors.New("masking tool arguments can invalidate JSON and is unsupported")
		}
		if check.Phase == "output" && !slices.Equal(check.Scopes, []string{"conversation"}) {
			return errors.New("output guards currently support conversation text only")
		}
	}
	return nil
}

// Resolve loads the mandatory baseline and optional additions using trusted namespace identity.
func Resolve(ctx context.Context, reader client.Reader, namespace string, assignment api.GuardrailAssignment) (*Bundle, error) {
	reader = scope.Snapshot(reader)
	orgNamespace, err := scope.Namespace(ctx, reader, namespace, api.ResourceScopeOrganisation)
	if err != nil {
		return nil, err
	}
	tenant := &api.Tenant{}
	if err := reader.Get(ctx, client.ObjectKey{Name: orgNamespace}, tenant); err != nil {
		return nil, fmt.Errorf("get organization guardrail settings: %w", err)
	}
	return resolve(ctx, reader, namespace, orgNamespace, tenant.Spec.Guardrails, assignment, nil)
}

// ValidateConfiguration checks proposed settings and policy changes against an effective assignment.
func ValidateConfiguration(ctx context.Context, reader client.Reader, namespace string, settings api.GuardrailSettings, assignment api.GuardrailAssignment, replacement *api.GuardrailPolicy) error {
	org, err := scope.Namespace(ctx, reader, namespace, api.ResourceScopeOrganisation)
	if err != nil {
		return err
	}
	_, err = resolve(ctx, reader, namespace, org, settings, assignment, replacement)
	return err
}

func resolve(ctx context.Context, reader client.Reader, namespace, orgNamespace string, settings api.GuardrailSettings, assignment api.GuardrailAssignment, replacement *api.GuardrailPolicy) (*Bundle, error) {
	var err error
	bundle := &Bundle{}
	refs := make([]api.ResourceReference, 0, len(settings.MandatoryPolicies)+len(assignment.Policies))
	for _, name := range settings.MandatoryPolicies {
		refs = append(refs, api.ResourceReference{Scope: api.ResourceScopeOrganisation, Name: name})
	}
	refs = append(refs, assignment.Policies...)
	seen := make(map[string]bool, len(refs))
	for index, ref := range refs {
		mandatory := index < len(settings.MandatoryPolicies)
		if !mandatory && ref.Scope == api.ResourceScopeOrganisation && slices.Contains(settings.MandatoryPolicies, ref.Name) {
			continue
		}
		selected := scope.Selection{
			Scope: ref.Scope,
			Kind:  api.OrganizationResourceKindGuardrailPolicy,
			Name:  ref.Name,
		}
		policyNamespace := orgNamespace
		if !mandatory {
			policyNamespace, err = scope.SelectedNamespace(ctx, reader, namespace, selected)
			if err != nil {
				return nil, err
			}
		}
		key := policyNamespace + "/" + ref.Name
		if seen[key] {
			return nil, fmt.Errorf("guardrail policy %q is assigned more than once", ref.Name)
		}
		seen[key] = true
		policy := replacement
		if policy == nil || policy.Namespace != policyNamespace || policy.Name != ref.Name {
			policy = &api.GuardrailPolicy{}
			err = reader.Get(ctx, client.ObjectKey{Namespace: policyNamespace, Name: ref.Name}, policy)
			if err != nil {
				return nil, fmt.Errorf("get guardrail policy %q: %w", ref.Name, err)
			}
		}
		if configuration.Staged(policy) {
			return nil, fmt.Errorf("guardrail policy %q is not saved yet", ref.Name)
		}
		if !policy.DeletionTimestamp.IsZero() {
			return nil, fmt.Errorf("guardrail policy %q is terminating", ref.Name)
		}
		err = bundle.appendPolicy(ctx, reader, policy.Namespace, policy, mandatory)
		if err != nil {
			return nil, err
		}
	}
	bundle.Revision, err = configurationRevision(settings, bundle.Checks)
	if err != nil {
		return nil, err
	}
	if err := bundle.compile(namespace); err != nil {
		return nil, err
	}
	return bundle, nil
}

// ConnectionRuntimeName is stable and distinct across source scopes.
func ConnectionRuntimeName(connection *api.GuardrailConnection) string {
	sum := sha256.Sum256([]byte(connection.Namespace + "/" + connection.Name))
	return "guardrail-" + hex.EncodeToString(sum[:8])
}

func (b *Bundle) compile(namespace string) error {
	guard := &agw.AIPromptGuard{Streaming: agw.PromptGuardStreamingModeEnabled}
	for _, resolved := range b.Checks {
		check := resolved.Check
		action := agw.REJECT
		rejectAction := agw.RejectAuditReject
		if check.Action == "mask" {
			action = agw.MASK
		}
		if check.Mode == "audit" {
			action = agw.AUDIT
			rejectAction = agw.RejectAuditAudit
		}
		failure := agw.FailClosed
		if check.FailureMode == "open" {
			failure = agw.FailOpen
		}
		guardrail := gatewayapi.GuardrailContext{
			CheckId:   check.ID,
			CheckName: check.Name,
			Guard:     "regex",
			Phase:     gatewayapi.GuardrailContextPhaseRequest,
			Message:   check.SafeExplanation,
			Scopes:    make([]gatewayapi.GuardrailContextScopes, 0, len(check.Scopes)),
		}
		if resolved.Policy != nil {
			guardrail.PolicyId = resolved.Policy.Name
			guardrail.PolicyName = resolved.Policy.Spec.DisplayName
		}
		if check.Phase == "output" {
			guardrail.Phase = gatewayapi.GuardrailContextPhaseResponse
		}
		request := agw.PromptguardRequest{}
		response := agw.PromptguardResponse{}
		for _, value := range check.Scopes {
			guardrail.Scopes = append(guardrail.Scopes, gatewayapi.GuardrailContextScopes(value))
			switch value {
			case "instructions":
				request.Scope = append(request.Scope, agw.ContentScopeSystemPrompt)
			case "conversation":
				request.Scope = append(request.Scope, agw.ContentScopeMessages)
			case "toolResults":
				request.Scope = append(request.Scope, agw.ContentScopeToolOutput)
			case "toolArguments":
				request.Scope = append(request.Scope, agw.ContentScopeToolInput)
			}
		}
		if check.Regex != nil {
			regex := &agw.Regex{Matches: check.Regex.Patterns, Action: &action}
			for _, builtin := range check.Regex.Builtins {
				regex.Builtins = append(regex.Builtins, agw.BuiltIn(builtin))
			}
			request.Regex = regex
			response.Regex = regex
		}
		if resolved.Connection != nil {
			connection := resolved.Connection
			name := ConnectionRuntimeName(connection)
			secret := &agw.LocalSecretKeyRef{Name: gwv1.ObjectName(name), Key: new("token")}
			defaultScopes := len(check.Scopes) == 2 &&
				slices.Contains(check.Scopes, "instructions") && slices.Contains(check.Scopes, "conversation")
			// Only regex and Bedrock custom scopes are verified because v1.8.1 rejects them for webhooks.
			if check.Phase == "input" && connection.Spec.Provider != "Bedrock" && !defaultScopes {
				return fmt.Errorf("check %q provider requires instructions and conversation scopes", check.ID)
			}
			switch connection.Spec.Provider {
			case "OpenAI":
				guardrail.Guard = "openAIModeration"
				if check.Phase == "output" {
					return errors.New("OpenAI moderation currently supports input checks only")
				}
				request.OpenAIModeration = &agw.OpenAIModeration{
					FailureMode: failure,
					Action:      &rejectAction,
					Policies:    &agw.OpenAIModerationPolicy{Auth: &agw.OpenAIModerationAuth{SecretRef: secret}},
				}
			case "Bedrock":
				guardrail.Guard = "bedrockGuardrails"
				if check.GuardrailID == "" || check.GuardrailVersion == "" {
					return errors.New("guardrail ID and version are required for Bedrock")
				}
				auth := &agw.AwsAuth{}
				if connection.Spec.SecretName != "" {
					auth.SecretRef = &agw.LocalSecretObjectRef{Name: gwv1.ObjectName(name)}
				}
				bedrock := &agw.BedrockGuardrails{
					FailureMode:         failure,
					Action:              &rejectAction,
					GuardrailIdentifier: check.GuardrailID,
					GuardrailVersion:    check.GuardrailVersion,
					Region:              connection.Spec.Region,
					Policies:            &agw.BedrockGuardrailsPolicy{Auth: &agw.BedrockGuardrailsAuth{AWS: auth}},
				}
				request.BedrockGuardrails = bedrock
				response.BedrockGuardrails = bedrock
			case "ModelArmor":
				guardrail.Guard = "googleModelArmor"
				parts := strings.Split(check.Template, "/")
				valid := len(parts) == 6 && parts[0] == "projects" && parts[2] == "locations" && parts[4] == "templates"
				if !valid {
					return errors.New("template must use projects/{project}/locations/{location}/templates/{template} for Model Armor")
				}
				gcp := &agw.GcpAuth{}
				if connection.Spec.SecretName != "" {
					gcp.SecretRef = &agw.LocalSecretKeyRef{Name: gwv1.ObjectName(name), Key: new("credentials.json")}
				}
				armor := &agw.GoogleModelArmor{
					FailureMode: failure,
					Action:      &rejectAction,
					ProjectID:   parts[1],
					Location:    &parts[3],
					TemplateID:  parts[5],
					Policies:    &agw.GoogleModelArmorPolicy{Auth: &agw.GoogleModelArmorAuth{GCP: gcp}},
				}
				request.GoogleModelArmor = armor
				response.GoogleModelArmor = armor
			case "AccuKnox", "Webhook":
				guardrail.Guard = "webhook"
				webhook := &agw.Webhook{
					BackendRef: gwv1.BackendObjectReference{
						Group:     new(gwv1.Group("agentgateway.dev")),
						Kind:      new(gwv1.Kind("AgentgatewayBackend")),
						Name:      gwv1.ObjectName(name),
						Namespace: new(gwv1.Namespace(namespace)),
					},
					FailureMode: failure,
					Action:      &rejectAction,
				}
				request.Webhook = webhook
				response.Webhook = webhook
			}
		}
		message := "Blocked by policy"
		if guardrail.PolicyName != "" {
			message = fmt.Sprintf("Blocked by policy named %q", guardrail.PolicyName)
		}
		if guardrail.Message != "" {
			message += ": " + guardrail.Message
		}
		body, err := json.Marshal(gatewayapi.GuardrailRejection{
			Error: gatewayapi.GuardrailError{
				Type:      gatewayapi.GuardrailErrorTypeInvalidRequestError,
				Code:      gatewayapi.ContentPolicyViolation,
				Message:   message,
				Guardrail: guardrail,
			},
		})
		if err != nil {
			return err
		}
		customResponse := &agw.CustomResponse{StatusCode: 422, Message: new(string(body))}
		request.CustomResponse = customResponse
		response.CustomResponse = customResponse
		if check.Phase == "input" {
			guard.Request = append(guard.Request, request)
			continue
		}
		guard.Response = append(guard.Response, response)
		if action == agw.MASK {
			// AgentGateway cannot mask a stream, so a match it left unmasked
			// blocks instead. A masked complete response no longer matches.
			block := response
			block.Regex = &agw.Regex{
				Matches:  response.Regex.Matches,
				Builtins: response.Regex.Builtins,
				Action:   new(agw.REJECT),
			}
			guard.Response = append(guard.Response, block)
		}
	}
	if len(guard.Request) > 8 || len(guard.Response) > 8 {
		return errors.New("effective guardrails exceed the gateway limit of eight checks per phase")
	}
	if len(b.Checks) > 0 {
		b.Guard = guard
	}
	return nil
}

// Apply attaches the complete effective bundle without discarding existing model/auth policies.
func (b *Bundle) Apply(policy *agw.AgentgatewayPolicy) {
	if b.Guard == nil {
		return
	}
	if policy.Spec.Backend == nil {
		policy.Spec.Backend = &agw.BackendFull{}
	}
	if policy.Spec.Backend.AI == nil {
		policy.Spec.Backend.AI = &agw.BackendAI{}
	}
	policy.Spec.Backend.AI.PromptGuard = b.Guard
	if policy.Spec.Traffic == nil {
		policy.Spec.Traffic = &agw.Traffic{}
	}
	if policy.Spec.Traffic.Transformation == nil {
		policy.Spec.Traffic.Transformation = &agw.TransformationOrConditional{}
	}
	if policy.Spec.Traffic.Transformation.Request == nil {
		policy.Spec.Traffic.Transformation.Request = &agw.Transform{}
	}
	request := policy.Spec.Traffic.Transformation.Request
	if request.Metadata == nil {
		request.Metadata = map[string]agw.CELExpression{}
	}
	request.Metadata["agentz_guardrail_revision"] = agw.CELExpression(strconv.Quote(b.Revision))
	if policy.Annotations == nil {
		policy.Annotations = map[string]string{}
	}
	policy.Annotations["agentz.accuknox.com/guardrail-revision"] = b.Revision
}

// CompilePolicy resolves and compiles a policy to validate its checks and scoped connections.
func CompilePolicy(ctx context.Context, reader client.Reader, namespace string, policy *api.GuardrailPolicy) (*Bundle, error) {
	bundle := &Bundle{}
	if err := bundle.appendPolicy(ctx, reader, namespace, policy, false); err != nil {
		return nil, err
	}
	var err error
	bundle.Revision, err = configurationRevision(api.GuardrailSettings{}, bundle.Checks)
	if err != nil {
		return nil, err
	}
	if err := bundle.compile(namespace); err != nil {
		return nil, err
	}
	return bundle, nil
}

func (b *Bundle) appendPolicy(ctx context.Context, reader client.Reader, namespace string, policy *api.GuardrailPolicy, mandatory bool) error {
	if err := validatePolicy(policy.Spec); err != nil {
		return fmt.Errorf("policy %q: %w", cmp.Or(policy.Spec.DisplayName, policy.Name), err)
	}
	for _, check := range policy.Spec.Checks {
		resolved := ResolvedCheck{Policy: policy, Check: check, Mandatory: mandatory}
		if check.Connection != nil {
			connection, err := b.resolveConnection(ctx, reader, namespace, *check.Connection)
			if err != nil {
				return err
			}
			resolved.Connection = connection
		}
		b.Checks = append(b.Checks, resolved)
	}
	return nil
}

// resolveConnection shares one validated credential snapshot across checks in a bundle.
func (b *Bundle) resolveConnection(ctx context.Context, reader client.Reader, namespace string, ref api.ResourceReference) (*api.GuardrailConnection, error) {
	ns, err := scope.SelectedNamespace(ctx, reader, namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  api.OrganizationResourceKindGuardrailConnection,
		Name:  ref.Name,
	})
	if err != nil {
		return nil, err
	}
	for _, connection := range b.Connections {
		if connection.Namespace == ns && connection.Name == ref.Name {
			return connection, nil
		}
	}
	connection := &api.GuardrailConnection{}
	err = reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, connection)
	if err != nil {
		return nil, fmt.Errorf("get guardrail provider: %w", err)
	}
	if configuration.Staged(connection) {
		return nil, fmt.Errorf("guardrail provider %q is not saved yet", ref.Name)
	}
	if !connection.DeletionTimestamp.IsZero() {
		return nil, errors.New("guardrail provider is terminating")
	}
	// Callers without a cluster-wide rule rely on the choice recorded when the
	// connection was saved. The controllers apply the full rule to its egress.
	saved := networkpolicy.Destinations{Private: connection.Spec.AllowPrivateEndpoint}
	if err := ValidateConnection(connection.Spec, saved); err != nil {
		return nil, err
	}
	if err := CheckCredentials(connection.Spec); err != nil {
		return nil, fmt.Errorf("guardrail provider %q is %w", connection.Spec.DisplayName, err)
	}
	b.Connections = append(b.Connections, connection)
	return connection, nil
}

type checkRevision struct {
	PolicyNamespace      string
	PolicyName           string
	PolicyUID            string
	PolicyGeneration     int64
	Check                api.GuardrailCheck
	ConnectionNamespace  string
	ConnectionName       string
	ConnectionUID        string
	ConnectionGeneration int64
	ConnectionSpec       *api.GuardrailConnectionSpec
}

type effectiveRevision struct {
	Settings api.GuardrailSettings
	Checks   []checkRevision
}

func configurationRevision(settings api.GuardrailSettings, checks []ResolvedCheck) (string, error) {
	snapshot := effectiveRevision{
		Settings: settings,
		Checks:   make([]checkRevision, 0, len(checks)),
	}
	for _, check := range checks {
		revision := checkRevision{
			PolicyNamespace:  check.Policy.Namespace,
			PolicyName:       check.Policy.Name,
			PolicyUID:        string(check.Policy.UID),
			PolicyGeneration: check.Policy.Generation,
			Check:            check.Check,
		}
		if check.Connection != nil {
			revision.ConnectionNamespace = check.Connection.Namespace
			revision.ConnectionName = check.Connection.Name
			revision.ConnectionUID = string(check.Connection.UID)
			revision.ConnectionGeneration = check.Connection.Generation
			revision.ConnectionSpec = &check.Connection.Spec
		}
		snapshot.Checks = append(snapshot.Checks, revision)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// boundedPatternWidth only admits regexes whose complete match fits inside the
// gateway's overlap. Anchors and unbounded repetitions need whole-output context.
func boundedPatternWidth(pattern *syntax.Regexp) (int, bool) {
	switch pattern.Op {
	case syntax.OpEmptyMatch, syntax.OpNoMatch:
		return 0, true
	case syntax.OpLiteral:
		if pattern.Flags&syntax.FoldCase != 0 {
			return len(pattern.Rune) * utf8.UTFMax, true
		}
		width := 0
		for _, value := range pattern.Rune {
			width += utf8.RuneLen(value)
		}
		return width, true
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 4, true
	case syntax.OpCapture, syntax.OpQuest:
		return boundedPatternWidth(pattern.Sub[0])
	case syntax.OpRepeat:
		if pattern.Max < 0 {
			return 0, false
		}
		width, valid := boundedPatternWidth(pattern.Sub[0])
		if !valid || width > 256 || pattern.Max > 256 {
			return 0, false
		}
		return width * pattern.Max, true
	case syntax.OpConcat:
		width := 0
		for _, part := range pattern.Sub {
			length, valid := boundedPatternWidth(part)
			if !valid {
				return 0, false
			}
			width += length
			if width > 256 {
				return 0, false
			}
		}
		return width, true
	case syntax.OpAlternate:
		width := 0
		for _, part := range pattern.Sub {
			length, valid := boundedPatternWidth(part)
			if !valid {
				return 0, false
			}
			width = max(width, length)
		}
		return width, true
	default:
		return 0, false
	}
}
