// Package enrollment gives a customer cluster its identity in the control plane.
package enrollment

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// GatewayID is the identity every gateway replica presents to workers.
func GatewayID(td spiffeid.TrustDomain) spiffeid.ID {
	return spiffeid.RequireFromSegments(td, "gateway")
}

// ServerID is the identity of the SPIRE Server that enrolls workers.
func ServerID(td spiffeid.TrustDomain) spiffeid.ID {
	return spiffeid.RequireFromSegments(td, "spire", "server")
}

// WorkerID names one enrollment, so certificates from an earlier enrollment
// never identify a worker that has since rejoined.
func WorkerID(td spiffeid.TrustDomain, installation, enrollment uuid.UUID) spiffeid.ID {
	return spiffeid.RequireFromSegments(td, "installation", installation.String(), "enrollment", enrollment.String())
}

// ParseWorkerID returns the installation and enrollment that a WorkerID names.
func ParseWorkerID(id spiffeid.ID) (installation, enrollment uuid.UUID, err error) {
	parts := strings.Split(id.Path(), "/")
	if len(parts) == 5 && parts[1] == "installation" && parts[3] == "enrollment" {
		installation, err = uuid.Parse(parts[2])
		if err == nil {
			enrollment, err = uuid.Parse(parts[4])
		}
		if err == nil && WorkerID(id.TrustDomain(), installation, enrollment) == id {
			return installation, enrollment, nil
		}
	}
	return uuid.Nil, uuid.Nil, fmt.Errorf("%q is not a worker identity", id)
}
