package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestHTTP2StreamingResponseSurvivesWriteTimeout(t *testing.T) {
	const (
		writeTimeout = 400 * time.Millisecond
		eventCount   = 10
		eventSpacing = 100 * time.Millisecond
	)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		for i := 0; i < eventCount; i++ {
			if _, err := fmt.Fprintf(w, "data: %d\n\n", i); err != nil {
				return
			}
			flusher.Flush()
			time.Sleep(eventSpacing)
		}
	}))
	t.Cleanup(backend.Close)

	port := getFreePort(t)
	listener := simpleListener(port, backend.URL, nil)
	listener.WriteTimeout = writeTimeout
	baseURL := buildAndStart(t, listener, nil)

	transport := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	resp, err := client.Get(baseURL + "/events")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err, "streaming response was reset even though data was still flowing")
	assert.Equal(t, eventCount, strings.Count(string(body), "data: "))
}
