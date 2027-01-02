package link

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"time"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/enrollment"
)

// Identity supplies this process's X.509-SVID and the bundles it trusts.
type Identity interface {
	x509svid.Source
	x509bundle.Source
}

func serverCredentials(identity Identity, authorize tlsconfig.Authorizer) credentials.TransportCredentials {
	cfg := tlsconfig.MTLSServerConfig(identity, identity, authorize)
	cfg.MinVersion = tls.VersionTLS13
	return credentials.NewTLS(cfg)
}

func clientCredentials(identity Identity, authorize tlsconfig.Authorizer, options ...tlsconfig.Option) credentials.TransportCredentials {
	cfg := tlsconfig.MTLSClientConfig(identity, identity, authorize, options...)
	cfg.MinVersion = tls.VersionTLS13
	return credentials.NewTLS(cfg)
}

// authorizeSelf admits the other replicas, which share one identity.
func authorizeSelf(identity Identity) tlsconfig.Authorizer {
	return func(id spiffeid.ID, _ [][]*x509.Certificate) error {
		self, err := identity.GetX509SVID()
		if err != nil {
			return err
		}
		return spiffeid.MatchID(self.ID)(id)
	}
}

func authorizeWorker(identity Identity) tlsconfig.Authorizer {
	return func(id spiffeid.ID, _ [][]*x509.Certificate) error {
		self, err := identity.GetX509SVID()
		if err != nil {
			return err
		}
		if err := spiffeid.MatchMemberOf(self.ID.TrustDomain())(id); err != nil {
			return err
		}
		_, _, err = enrollment.ParseWorkerID(id)
		return err
	}
}

type workerPeer struct {
	id           spiffeid.ID
	installation uuid.UUID
	enrollment   uuid.UUID
}

// authenticated limits ctx to the life of the certificate the worker presented.
func authenticated(ctx context.Context) (context.Context, context.CancelFunc, workerPeer, error) {
	cert, err := peerCertificate(ctx)
	if err != nil {
		return nil, nil, workerPeer{}, err
	}
	id, err := x509svid.IDFromCert(cert)
	if err != nil {
		return nil, nil, workerPeer{}, status.Error(codes.Unauthenticated, err.Error())
	}
	installation, enrolled, err := enrollment.ParseWorkerID(id)
	if err != nil {
		return nil, nil, workerPeer{}, status.Error(codes.Unauthenticated, err.Error())
	}
	if !time.Now().Before(cert.NotAfter) {
		return nil, nil, workerPeer{}, errExpired
	}
	ctx, cancel := context.WithDeadlineCause(ctx, cert.NotAfter, errExpired)
	return ctx, cancel, workerPeer{id: id, installation: installation, enrollment: enrolled}, nil
}

var errExpired = status.Error(codes.Unauthenticated, "The certificate for this connection has expired")

func peerCertificate(ctx context.Context) (*x509.Certificate, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "the connection has no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.PeerCertificates) == 0 {
		return nil, status.Error(codes.Unauthenticated, "the connection has no peer certificate")
	}
	return info.State.PeerCertificates[0], nil
}
