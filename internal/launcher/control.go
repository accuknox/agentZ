package launcher

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	errRelayUnavailable = errors.New("AgentZ relay is unavailable")
	errRelayOwnership   = errors.New("another process is using the relay port. It could not be verified as this profile's relay")
)

// controlRelay sends a control operation signed with the owner key. The relay
// proves that it holds the same key by signing its response.
func (p *profile) controlRelay(ctx context.Context, operation string) (*http.Response, error) {
	method := http.MethodGet
	if operation == "stop" {
		method = http.MethodPost
	}
	request, err := http.NewRequestWithContext(ctx, method, p.address+"/relay/"+operation, nil)
	if err != nil {
		return nil, err
	}

	nonce := strconv.FormatInt(time.Now().Unix(), 10) + ":" + rand.Text()
	message := operation + ":" + nonce
	signature := hmac.New(sha256.New, []byte(p.ownerKey))
	signature.Write([]byte(message))
	request.Header.Set("X-AgentZ-Relay-Nonce", nonce)
	request.Header.Set("Authorization", "AgentZ-HMAC "+hex.EncodeToString(signature.Sum(nil)))

	client := &http.Client{
		// Idle probe connections can otherwise keep Shutdown waiting for headers.
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       time.Second,
		CheckRedirect: refuseRedirect,
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errRelayUnavailable, err)
	}

	signature.Reset()
	signature.Write([]byte("response:" + message))
	expected := hex.EncodeToString(signature.Sum(nil))
	proof := response.Header.Get("X-AgentZ-Relay-Proof")
	if response.StatusCode != http.StatusOK || !hmac.Equal([]byte(proof), []byte(expected)) {
		response.Body.Close()
		return nil, fmt.Errorf("relay at %s: %w", p.address, errRelayOwnership)
	}
	return response, nil
}

// serveControl answers the owner's status and stop operations.
func (p *profile) serveControl(w http.ResponseWriter, r *http.Request, stop context.CancelFunc) {
	operation := strings.TrimPrefix(r.URL.Path, "/relay/")
	nonce := r.Header.Get("X-AgentZ-Relay-Nonce")
	timestamp, _, _ := strings.Cut(nonce, ":")
	issued, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || time.Since(time.Unix(issued, 0)).Abs() > 30*time.Second {
		http.Error(w, "Relay owner authentication required.", http.StatusUnauthorized)
		return
	}

	message := operation + ":" + nonce
	signature := hmac.New(sha256.New, []byte(p.ownerKey))
	signature.Write([]byte(message))
	credential := strings.TrimPrefix(r.Header.Get("Authorization"), "AgentZ-HMAC ")
	if !hmac.Equal([]byte(credential), []byte(hex.EncodeToString(signature.Sum(nil)))) {
		http.Error(w, "Relay owner authentication required.", http.StatusUnauthorized)
		return
	}

	signature.Reset()
	signature.Write([]byte("response:" + message))
	w.Header().Set("X-AgentZ-Relay-Proof", hex.EncodeToString(signature.Sum(nil)))
	w.Header().Set("X-AgentZ-Relay-Pid", strconv.Itoa(os.Getpid()))
	w.Header().Set("X-AgentZ-Relay-Lifetime", "app")
	fmt.Fprintln(w, "AgentZ relay running at "+p.address)
	if r.Method == http.MethodPost {
		stop()
	}
}
