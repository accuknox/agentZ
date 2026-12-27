package enrollment

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
	agentv1 "github.com/spiffe/spire-api-sdk/proto/spire/api/server/agent/v1"
	entryv1 "github.com/spiffe/spire-api-sdk/proto/spire/api/server/entry/v1"
	"github.com/spiffe/spire-api-sdk/proto/spire/api/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// WorkerUID is the only user inside the worker pod that receives its identity.
const WorkerUID = 10001

// AuthorityConfig locates the SPIRE Server and the public addresses that
// workers connect to.
type AuthorityConfig struct {
	ServerAddr           string
	PublicSPIREAddress   string
	PublicGatewayAddress string
}

type authorityAddress struct{ name, value string }

// Validate reports the first address that is not a host and port.
func (c AuthorityConfig) Validate() error {
	addresses := []authorityAddress{
		{"spire server addr", c.ServerAddr},
		{"spire public addr", c.PublicSPIREAddress},
		{"cluster public addr", c.PublicGatewayAddress},
	}
	for _, address := range addresses {
		if _, _, err := net.SplitHostPort(address.value); err != nil {
			return fmt.Errorf("%s must be a host and port: %w", address.name, err)
		}
	}
	return nil
}

// Authority manages worker identities in the SPIRE Server.
type Authority struct {
	cfg      AuthorityConfig
	conn     *grpc.ClientConn
	td       spiffeid.TrustDomain
	identity *workloadapi.X509Source
}

// NewAuthority connects to the SPIRE Server API with the gateway's identity,
// which must have admin access.
func NewAuthority(cfg AuthorityConfig, identity *workloadapi.X509Source) (*Authority, error) {
	svid, err := identity.GetX509SVID()
	if err != nil {
		return nil, fmt.Errorf("read gateway identity: %w", err)
	}
	td := svid.ID.TrustDomain()
	tls := tlsconfig.MTLSClientConfig(identity, identity, tlsconfig.AuthorizeID(ServerID(td)))
	conn, err := grpc.NewClient(cfg.ServerAddr, grpc.WithTransportCredentials(credentials.NewTLS(tls)))
	if err != nil {
		return nil, fmt.Errorf("connect to SPIRE server: %w", err)
	}
	return &Authority{cfg: cfg, conn: conn, td: td, identity: identity}, nil
}

// Close releases the connection to the SPIRE Server.
func (a *Authority) Close() error { return a.conn.Close() }

// Invite returns an invitation that lets one worker obtain the enrollment's
// WorkerID before ttl passes.
func (a *Authority) Invite(ctx context.Context, organizationID string, installation, enrollment uuid.UUID, ttl time.Duration) (Invitation, error) {
	bundle, err := a.identity.GetX509BundleForTrustDomain(a.td)
	if err != nil {
		return Invitation{}, fmt.Errorf("read trust bundle: %w", err)
	}
	trusted, err := bundle.Marshal()
	if err != nil {
		return Invitation{}, fmt.Errorf("encode trust bundle: %w", err)
	}
	token, err := agentv1.NewAgentClient(a.conn).CreateJoinToken(ctx, &agentv1.CreateJoinTokenRequest{
		Ttl: int32(ttl.Seconds()),
	})
	if err != nil {
		return Invitation{}, fmt.Errorf("create join token: %w", err)
	}
	// The enrollment ID names the entry, which leads Retire to the agent.
	res, err := entryv1.NewEntryClient(a.conn).BatchCreateEntry(ctx, &entryv1.BatchCreateEntryRequest{
		Entries: []*types.Entry{{
			Id:        enrollment.String(),
			SpiffeId:  protoID(WorkerID(a.td, installation, enrollment)),
			ParentId:  protoID(spiffeid.RequireFromSegments(a.td, "spire", "agent", "join_token", token.Value)),
			Selectors: []*types.Selector{{Type: "unix", Value: "uid:" + strconv.Itoa(WorkerUID)}},
		}},
		OutputMask: &types.EntryMask{},
	})
	if err != nil {
		return Invitation{}, fmt.Errorf("register worker identity: %w", err)
	}
	if err := statusError(res.Results[0].Status); err != nil {
		return Invitation{}, fmt.Errorf("register worker identity: %w", err)
	}
	return Invitation{
		OrganizationID: organizationID,
		InstallationID: installation,
		EnrollmentID:   enrollment,
		TrustDomain:    a.td,
		TrustBundle:    string(trusted),
		SPIREAddress:   a.cfg.PublicSPIREAddress,
		GatewayAddress: a.cfg.PublicGatewayAddress,
		JoinToken:      token.Value,
	}, nil
}

// Retire stops SPIRE from renewing an enrollment's certificates. Certificates
// already issued stay valid until they expire, so callers deny access first.
func (a *Authority) Retire(ctx context.Context, enrollment uuid.UUID) error {
	entries := entryv1.NewEntryClient(a.conn)
	entry, err := entries.GetEntry(ctx, &entryv1.GetEntryRequest{Id: enrollment.String()})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find worker identity: %w", err)
	}
	// The entry goes last, because a retry needs it to find the agent.
	_, err = agentv1.NewAgentClient(a.conn).DeleteAgent(ctx, &agentv1.DeleteAgentRequest{Id: entry.ParentId})
	if err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("remove worker agent: %w", err)
	}
	res, err := entries.BatchDeleteEntry(ctx, &entryv1.BatchDeleteEntryRequest{Ids: []string{entry.Id}})
	if err != nil {
		return fmt.Errorf("remove worker identity: %w", err)
	}
	err = statusError(res.Results[0].Status)
	if err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("remove worker identity: %w", err)
	}
	return nil
}

func protoID(id spiffeid.ID) *types.SPIFFEID {
	return &types.SPIFFEID{TrustDomain: id.TrustDomain().Name(), Path: id.Path()}
}

func statusError(s *types.Status) error { return status.Error(codes.Code(s.Code), s.Message) }
