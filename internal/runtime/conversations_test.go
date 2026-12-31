package runtime

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type admitStream struct {
	grpc.ServerStream
	ctx    context.Context
	frames []*pb.ConversationInput
}

func (s *admitStream) Context() context.Context { return s.ctx }

func (s *admitStream) Recv() (*pb.ConversationInput, error) {
	if len(s.frames) == 0 {
		return nil, io.EOF
	}
	frame := s.frames[0]
	s.frames = s.frames[1:]
	return frame, nil
}

func (s *admitStream) SendAndClose(*pb.Admission) error { return errors.New("admitted") }

type admissionCase struct {
	name    string
	ref     *pb.ConversationRef
	content string
	code    codes.Code
}

// Admission reads the conversation while it verifies the target. An input for
// another scope must neither write a Lease nor say more than the refusal.
func TestAdmitRefusesUnverifiedTarget(t *testing.T) {
	t.Parallel()
	ref := func(change func(*pb.ConversationRef)) *pb.ConversationRef {
		r := &pb.ConversationRef{Agent: scopedRef(), SessionId: "ses_1"}
		change(r)
		return r
	}
	foreign := func(r *pb.ConversationRef) {
		r.Agent.Scope.InstallationId, r.Agent.Scope.Workspace.InstallationId = "another", "another"
	}
	cases := []admissionCase{
		{
			name:    "foreign installation",
			ref:     ref(foreign),
			content: `{"text":"hello"}`,
			code:    codes.PermissionDenied,
		},
		{
			name:    "foreign installation, bad content",
			ref:     ref(foreign),
			content: `{`,
			code:    codes.PermissionDenied,
		},
		{
			name:    "valid target, bad content",
			ref:     &pb.ConversationRef{Agent: scopedRef(), SessionId: "ses_1"},
			content: `{`,
			code:    codes.InvalidArgument,
		},
		{
			name:    "replaced agent",
			ref:     ref(func(r *pb.ConversationRef) { r.Agent.Uid = "old" }),
			content: `{}`,
			code:    codes.NotFound,
		},
		{
			name:    "invalid conversation",
			ref:     ref(func(r *pb.ConversationRef) { r.SessionId = "../ses" }),
			content: `{}`,
			code:    codes.InvalidArgument,
		},
		{
			name:    "no agent",
			ref:     &pb.ConversationRef{SessionId: "ses_1"},
			content: `{}`,
			code:    codes.InvalidArgument,
		},
		{name: "no conversation", content: `{}`, code: codes.InvalidArgument},
	}
	for _, tt := range cases {
		for _, hold := range []bool{false, true} {
			t.Run(tt.name+map[bool]string{false: "", true: ", hold"}[hold], func(t *testing.T) {
				t.Parallel()
				agent := scopedAgent(api.ScopeNamespace(api.ResourceScopeWorkspace, "one"))
				f := newAgentFixture(t, 1, agent)
				kube := fake.NewClientset(&coordinationv1.Lease{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: agent.Namespace,
						Name:      agent.Name + api.AgentActivityLeaseSuffix,
					},
				})
				local := agentexec.Local{
					Leases:    kube.CoordinationV1(),
					Resources: f.client,
					Activity:  &agentexec.Activity{},
					Open: func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
						return nil, errors.New("no agent in this test")
					},
				}
				server := &conversations{reader: f.client, local: local}
				err := server.Admit(&admitStream{
					ctx: t.Context(),
					frames: []*pb.ConversationInput{{
						Conversation: tt.ref,
						Id:           uuid.NewString(),
						DispatchId:   1,
						MessageId:    "msg_1",
						ActorJson:    []byte(`{"id":"user","type":"user"}`),
						ContentJson:  []byte(tt.content),
						Hold:         hold,
					}},
				})
				if status.Code(err) != tt.code {
					t.Fatalf("admission = %v, want %v", err, tt.code)
				}
				for _, action := range kube.Actions() {
					if action.GetVerb() != "get" {
						t.Fatalf("a refused admission attempted to %s a Lease", action.GetVerb())
					}
				}
			})
		}
	}
}
