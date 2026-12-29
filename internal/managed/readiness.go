package managed

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"
)

// CheckReadiness probes the selected server only after binding its address
// or authenticating the instance. Do not follow redirects or use proxies.
func CheckReadiness(ctx context.Context, listen string) error {
	bound, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		return err
	}
	addr := *bound
	if addr.IP.IsUnspecified() {
		addr.IP = net.IPv4(127, 0, 0, 1)
		if bound.IP.To4() == nil {
			addr.IP = net.IPv6loopback
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr.String()+"/api/v1/health", nil)
	if err != nil {
		return err
	}
	transport := http.Transport{DisableKeepAlives: true}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct{ Status string }
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&result) != nil || result.Status != "ok" {
		return errors.New("storage is not ready")
	}
	return nil
}
