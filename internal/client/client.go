package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/chenshao/rags/internal/config"
	"github.com/chenshao/rags/internal/query"
)

const defaultTimeout = 60 * time.Second

// SearchRequest is sent to a public rags server.
type SearchRequest struct {
	IncludeHits bool     `json:"include_hits,omitempty"`
	Queries     []string `json:"queries"`
	TopK        int      `json:"top_k"`
	Dedup       bool     `json:"dedup"`
	Explore     bool     `json:"explore"`
	PathPrefix  string   `json:"path_prefix,omitempty"`
}

// SearchResponse is returned by a public rags server.
type SearchResponse struct {
	Hits   *[]query.Result `json:"hits,omitempty"`
	Output string          `json:"output"`
	Error  string          `json:"error,omitempty"`
}

// RemoteSearch sends a search request to a public rags server endpoint.
func RemoteSearch(endpoint string, req SearchRequest) (SearchResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("marshal request: %w", err)
	}

	searchURL, err := config.ClientSearchURL(endpoint)
	if err != nil {
		return SearchResponse{}, err
	}

	httpClient := &http.Client{Timeout: defaultTimeout}
	if config.IsUnixEndpoint(endpoint) {
		socketPath, err := config.UnixSocketPath(endpoint)
		if err != nil {
			return SearchResponse{}, err
		}
		httpClient.Transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: 10 * time.Second}
				return d.DialContext(ctx, "unix", socketPath)
			},
		}
	}

	httpReq, err := http.NewRequest(http.MethodPost, searchURL, bytes.NewReader(body))
	if err != nil {
		return SearchResponse{}, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("connect to public rags server (%s): %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return SearchResponse{}, fmt.Errorf("public rags server error (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var out SearchResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return SearchResponse{}, fmt.Errorf("parse response: %w", err)
	}
	if out.Error != "" {
		return SearchResponse{}, fmt.Errorf("%s", out.Error)
	}
	return out, nil
}
