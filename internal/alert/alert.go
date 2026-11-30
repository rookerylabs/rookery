// Package alert delivers unit-failure notifications to ntfy topics,
// Telegram chats, and generic JSON webhooks. Destinations are declared as
// URLs so one flag configures any mix:
//
//	ntfy://ntfy.sh/my-topic          POST message with a Title header
//	telegram://BOT_TOKEN@CHAT_ID     Bot API sendMessage
//	https://example.com/hook         POST {"title": ..., "message": ...}
package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RedactSpec masks embedded secrets (Telegram bot tokens, webhook credentials
// and query params) before logging or exposing alert specs via the settings API.
func RedactSpec(spec string) string {
	if strings.TrimSpace(spec) == "" {
		return ""
	}
	parts := strings.Split(spec, ",")
	out := make([]string, 0, len(parts))
	for _, entry := range parts {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		switch {
		case strings.HasPrefix(entry, "telegram://"):
			_, chat, ok := strings.Cut(strings.TrimPrefix(entry, "telegram://"), "@")
			if ok && chat != "" {
				out = append(out, "telegram://***@"+chat)
			} else {
				out = append(out, "telegram://***")
			}
		case strings.HasPrefix(entry, "ntfy://"):
			u, err := url.Parse("https://" + strings.TrimPrefix(entry, "ntfy://"))
			if err != nil {
				out = append(out, "ntfy://***")
				continue
			}
			u.User = nil
			u.RawQuery = ""
			out = append(out, "ntfy://"+strings.TrimPrefix(u.String(), "https://"))
		default:
			out = append(out, redactURL(entry))
		}
	}
	return strings.Join(out, ",")
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	if u.User != nil {
		u.User = url.User("***")
	}
	if strings.HasPrefix(u.Path, "/bot") {
		if idx := strings.Index(u.Path[4:], "/"); idx >= 0 {
			u.Path = "/bot***" + u.Path[4+idx:]
		} else {
			u.Path = "/bot***"
		}
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

func alertTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if ip.IP.IsLinkLocalUnicast() || ip.IP.IsLinkLocalMulticast() || ip.IP.IsUnspecified() {
				return nil, fmt.Errorf("blocked alert destination address %s", ip.IP)
			}
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
	}
	return tr
}

// Notifier fans one message out to every configured destination.
type Notifier struct {
	targets []target
	client  *http.Client
}

type target struct {
	kind string // ntfy, telegram, webhook
	url  string // ready-to-POST URL
}

// Parse builds a Notifier from a comma-separated destination list.
func Parse(spec string) (*Notifier, error) {
	n := &Notifier{client: &http.Client{
		Timeout:   10 * time.Second,
		Transport: alertTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		switch {
		case strings.HasPrefix(entry, "ntfy://"):
			n.targets = append(n.targets, target{kind: "ntfy", url: "https://" + strings.TrimPrefix(entry, "ntfy://")})
		case strings.HasPrefix(entry, "telegram://"):
			token, chat, ok := strings.Cut(strings.TrimPrefix(entry, "telegram://"), "@")
			if !ok || token == "" || chat == "" {
				return nil, fmt.Errorf("alert destination must be telegram://BOT_TOKEN@CHAT_ID")
			}
			n.targets = append(n.targets, target{kind: "telegram",
				url: "https://api.telegram.org/bot" + token + "/sendMessage?chat_id=" + url.QueryEscape(chat)})
		case strings.HasPrefix(entry, "http://"), strings.HasPrefix(entry, "https://"):
			u, err := url.Parse(entry)
			if err != nil || u.Host == "" {
				return nil, fmt.Errorf("invalid alert webhook URL")
			}
			n.targets = append(n.targets, target{kind: "webhook", url: entry})
		default:
			return nil, fmt.Errorf("alert destination %q: use ntfy://, telegram://, or http(s)://", redactURL(entry))
		}
	}
	if len(n.targets) == 0 {
		return nil, fmt.Errorf("no alert destinations configured")
	}
	return n, nil
}

// Send delivers title+message to every destination. Failures are logged,
// not returned — one dead webhook must not stop the others, and the caller
// (a background watcher) has nobody to report to anyway.
func (n *Notifier) Send(ctx context.Context, title, message string) {
	for _, t := range n.targets {
		if err := n.send(ctx, t, title, message); err != nil {
			log.Printf("alert %s: %v", t.kind, err)
		}
	}
}

// SendErr delivers title+message to every destination and returns any combined
// delivery errors (used by the test-alert API endpoint).
func (n *Notifier) SendErr(ctx context.Context, title, message string) error {
	var errs []error
	for _, t := range n.targets {
		if err := n.send(ctx, t, title, message); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.kind, err))
		}
	}
	return errors.Join(errs...)
}

func (n *Notifier) send(ctx context.Context, t target, title, message string) error {
	var req *http.Request
	var err error
	switch t.kind {
	case "ntfy":
		req, err = http.NewRequestWithContext(ctx, "POST", t.url, strings.NewReader(message))
		if err == nil {
			req.Header.Set("Title", title)
		}
	case "telegram":
		body, _ := json.Marshal(map[string]string{"text": title + "\n" + message})
		req, err = http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	default: // webhook
		body, _ := json.Marshal(map[string]string{"title": title, "message": message})
		req, err = http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return fmt.Errorf("%s: request error", redactURL(t.url))
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: delivery failed", redactURL(t.url))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s: status %d", redactURL(t.url), resp.StatusCode)
	}
	return nil
}
