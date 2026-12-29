package utils

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	awsIPv6IMDS = netip.MustParseAddr("fd00:ec2::254")
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix = netip.MustParsePrefix("198.18.0.0/15")
)

// ValidateLLMBaseURL 校验 LLM/代理上游 base_url 的协议与主机，防止非 http(s) 协议、云元数据端点及未授权私网/回环 SSRF。
func ValidateLLMBaseURL(rawURL string, allowPrivate bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid base_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("base_url scheme %q is not allowed (only http and https are supported)", u.Scheme)
	}
	if u.User != nil {
		return errors.New("base_url must not contain embedded user credentials")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return errors.New("base_url host is required")
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	switch lowerHost {
	case "metadata", "metadata.google.internal", "metadata.goog", "instance-data":
		return fmt.Errorf("base_url host %q is a forbidden metadata endpoint", host)
	}

	if addr, pErr := netip.ParseAddr(host); pErr == nil {
		return ValidateTargetAddr(addr, allowPrivate)
	}

	if !allowPrivate {
		if lowerHost == "localhost" ||
			strings.HasSuffix(lowerHost, ".localhost") ||
			strings.HasSuffix(lowerHost, ".local") ||
			strings.HasSuffix(lowerHost, ".internal") {
			return fmt.Errorf("base_url host %q is forbidden when private endpoints are disabled", host)
		}
	}
	return nil
}

// ValidateTargetAddr 校验解析出的目标 IP 是否安全可连：全环境永远封禁未指定/多播/链路本地(含云元数据 169.254.169.254)，
// 非 allowPrivate 时同时封禁回环与 RFC1918/ULA/CGNAT 私网地址。
func ValidateTargetAddr(addr netip.Addr, allowPrivate bool) error {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return errors.New("invalid target IP address")
	}
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr == awsIPv6IMDS {
		return fmt.Errorf("target IP %s is forbidden (link-local/metadata/unspecified/multicast)", addr)
	}
	if !allowPrivate {
		if addr.IsLoopback() || addr.IsPrivate() || cgnatPrefix.Contains(addr) || benchPrefix.Contains(addr) {
			return fmt.Errorf("target IP %s is forbidden (loopback/private network SSRF protection)", addr)
		}
	}
	return nil
}

// SafeDialContext 返回防 DNS Rebinding 的安全拨号函数：先解析全部 IP 并校验，再直接连接已校验 IP。
func SafeDialContext(allowPrivateFn func() bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("invalid dial address %q: %w", address, err)
		}
		allowPrivate := false
		if allowPrivateFn != nil {
			allowPrivate = allowPrivateFn()
		}
		if ip, pErr := netip.ParseAddr(host); pErr == nil {
			if vErr := ValidateTargetAddr(ip, allowPrivate); vErr != nil {
				return nil, vErr
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		ips, lErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if lErr != nil {
			return nil, lErr
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no IP addresses resolved for host %q", host)
		}
		for _, ip := range ips {
			if vErr := ValidateTargetAddr(ip, allowPrivate); vErr != nil {
				return nil, vErr
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, lastErr
	}
}

// SafeCheckRedirect 阻止 HTTP 重定向绕过 SSRF 防护跳往内网/元数据或非 http(s) 地址。
func SafeCheckRedirect(allowPrivateFn func() bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 redirects")
		}
		allowPrivate := false
		if allowPrivateFn != nil {
			allowPrivate = allowPrivateFn()
		}
		return ValidateLLMBaseURL(req.URL.String(), allowPrivate)
	}
}
