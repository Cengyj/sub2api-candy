package service

import (
	"context"
	"errors"
	"net/http"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

// CandyMonitorAdmissionGuard checks one attempt. The implementation owns the
// managed-group and account snapshots. An account-wide pause also applies
// to API keys with no assigned group.
type CandyMonitorAdmissionGuard interface {
	CheckCandyMonitorAdmission(ctx context.Context, groupID *int64, accountID int64) error
}

// Publish the guard before serving traffic. Background workers can already hold
// a reference to the gateway at startup. Keep the guard installed even while
// policies are disabled so unresolved actions remain protected.
func (s *OpenAIGatewayService) SetCandyMonitorAdmissionGuard(guard CandyMonitorAdmissionGuard) {
	if s != nil && guard != nil {
		s.candyAdmission.Store(&guard)
	}
}

// ErrOpenAIAdmissionDenied is local. Never treat it as a transport failure,
// retry a pinned turn, or expose details of a membership or database error.
var ErrOpenAIAdmissionDenied = errors.New("openai account admission denied")

func (s *OpenAIGatewayService) checkOpenAIAdmission(ctx context.Context, groupID *int64, accountID int64) error {
	if s == nil {
		return nil
	}
	guard := s.candyAdmission.Load()
	if guard != nil && (*guard).CheckCandyMonitorAdmission(ctx, groupID, accountID) != nil {
		return ErrOpenAIAdmissionDenied
	}
	return nil
}

// Check the authenticated direct group after waiting for slots, immediately
// before each HTTP attempt. Retain cancellation through the client context.
func (s *OpenAIGatewayService) admitOpenAIRequest(ctx context.Context, c *gin.Context, account *Account, req *http.Request) error {
	if s == nil || s.candyAdmission.Load() == nil || c == nil || account == nil || !account.IsOpenAI() {
		return nil
	}
	apiKey := getAPIKeyFromContext(c)
	if apiKey == nil {
		return nil
	}
	if err := s.checkOpenAIAdmission(ctx, apiKey.GroupID, account.ID); err != nil {
		if req != nil && req.Body != nil {
			_ = req.Body.Close()
		}
		return err
	}
	return nil
}

func openAIAdmissionReconnectError() error {
	return NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "no available accounts, please reconnect", ErrOpenAIAdmissionDenied)
}

// Pool requests may be retried after waiting or kept for delayed prewarming.
// Capture only the routing IDs and use the context of the actual dial.
func (s *OpenAIGatewayService) openAIWSDialAdmission(groupID, accountID int64) func(context.Context) error {
	return func(ctx context.Context) error {
		return s.checkOpenAIAdmission(ctx, &groupID, accountID)
	}
}
