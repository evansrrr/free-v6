package mihomo

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

const NodeSelectionGroup = "🚀 节点选择"

type ControllerStatus struct {
	Version string
	Proxies map[string]ProxyStatus
}

type ProxyStatus struct {
	Type string `json:"type"`
	Now  string `json:"now"`
}

func WaitReady(ctx context.Context, address string, interval time.Duration) error {
	if address == "" {
		return fmt.Errorf("mihomo controller address is empty")
	}
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	for {
		connection, err := net.DialTimeout("tcp", address, interval)
		if err == nil {
			_ = connection.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for mihomo controller %s: %w", address, ctx.Err())
		case <-time.After(interval):
		}
	}
}

// CheckController reads version and proxy groups from the mihomo API.
// secret is the external-controller secret from the rendered config; when
// non-empty every request carries it as a Bearer token (mihomo ignores the
// header on instances configured without a secret).
func CheckController(ctx context.Context, address, secret string) (ControllerStatus, error) {
	var status ControllerStatus
	if address == "" {
		return status, fmt.Errorf("mihomo controller address is empty")
	}
	baseURL := address
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		baseURL = "http://" + baseURL
	}
	client := &http.Client{Timeout: 3 * time.Second}
	if err := getControllerJSON(ctx, client, baseURL+"/version", secret, &status); err != nil {
		return ControllerStatus{}, fmt.Errorf("read mihomo version: %w", err)
	}
	var proxyResponse struct {
		Proxies map[string]ProxyStatus `json:"proxies"`
	}
	if err := getControllerJSON(ctx, client, baseURL+"/proxies", secret, &proxyResponse); err != nil {
		return ControllerStatus{}, fmt.Errorf("read mihomo proxies: %w", err)
	}
	status.Proxies = proxyResponse.Proxies
	if _, ok := status.Proxies[NodeSelectionGroup]; !ok {
		return ControllerStatus{}, fmt.Errorf("mihomo proxy group %q is missing", NodeSelectionGroup)
	}
	return status, nil
}

func getControllerJSON(ctx context.Context, client *http.Client, url, secret string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if secret != "" {
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("HTTP %s", response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		return err
	}
	return nil
}
