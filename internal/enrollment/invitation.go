package enrollment

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// Invitation lets one cluster join its installation. It carries a single-use
// secret and everything the worker needs to recognize the control plane.
type Invitation struct {
	OrganizationID string               `json:"organization_id"`
	InstallationID uuid.UUID            `json:"installation_id"`
	EnrollmentID   uuid.UUID            `json:"enrollment_id"`
	TrustDomain    spiffeid.TrustDomain `json:"trust_domain"`
	// TrustBundle holds the PEM certificates that authenticate both addresses.
	TrustBundle    string `json:"trust_bundle"`
	SPIREAddress   string `json:"spire_address"`
	GatewayAddress string `json:"gateway_address"`
	JoinToken      string `json:"join_token"`
}

// Encode returns the text an administrator copies into the worker installation.
func (i Invitation) Encode() (string, error) {
	raw, err := json.Marshal(i)
	if err != nil {
		return "", fmt.Errorf("encode invitation token: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// ReadInvitation reads an encoded invitation from a file.
func ReadInvitation(path string) (Invitation, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return Invitation{}, fmt.Errorf("read invitation token: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		return Invitation{}, fmt.Errorf("the invitation token is incomplete or damaged. Copy it again from AgentZ: %w", err)
	}
	var invitation Invitation
	if err := json.Unmarshal(raw, &invitation); err != nil {
		return Invitation{}, fmt.Errorf("the invitation token is incomplete or damaged. Copy it again from AgentZ: %w", err)
	}
	_, err = x509bundle.Parse(invitation.TrustDomain, []byte(invitation.TrustBundle))
	if err != nil {
		return Invitation{}, fmt.Errorf("the invitation token has no usable trust bundle: %w", err)
	}
	return invitation, nil
}
