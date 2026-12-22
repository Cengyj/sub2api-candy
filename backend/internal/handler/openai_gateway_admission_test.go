package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIAdmissionHTTPDenialUsesLocalCapacityError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &OpenAIGatewayHandler{}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	require.False(t, h.handleOpenAIAdmissionDenied(c, errors.New("upstream fault"), false))
	require.False(t, c.Writer.Written())
	require.True(t, h.handleOpenAIAdmissionDenied(c, fmt.Errorf("private: %w", service.ErrOpenAIAdmissionDenied), false))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Contains(t, recorder.Body.String(), "No available accounts")
	require.NotContains(t, recorder.Body.String(), "private")
}

func TestOpenAIAdmissionAfterQueueKeepaliveTerminatesResponsesStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &OpenAIGatewayHandler{}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Header("Content-Type", "text/event-stream")
	_, err := c.Writer.WriteString(": waiting\n\n")
	require.NoError(t, err)
	c.Writer.Flush()
	require.True(t, h.handleOpenAIAdmissionDenied(c, service.ErrOpenAIAdmissionDenied, true))
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), "event: response.failed")
	require.NotContains(t, recorder.Body.String(), "event: error")
}

func TestOpenAIAdmissionWSLocalDenialNeverReportsAccountFailure(t *testing.T) {
	err := service.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater, "please reconnect", service.ErrOpenAIAdmissionDenied)
	require.False(t, shouldReportOpenAIWSProxyAccountFailure(fmt.Errorf("turn: %w", err)))
	require.True(t, shouldReportOpenAIWSProxyAccountFailure(errors.New("upstream failure")))
}
