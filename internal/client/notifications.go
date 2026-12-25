package client

import (
	"context"
	"net/http"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

func (c *Client) NotificationsStatus(ctx context.Context) (apitypes.NotificationStatus, error) {
	var out apitypes.NotificationStatus
	_, err := c.authed(ctx, http.MethodGet, "/api/notifications/status", nil, &out)
	return out, err
}

func (c *Client) NotificationChannels(ctx context.Context) ([]apitypes.NotificationChannel, error) {
	var out []apitypes.NotificationChannel
	_, err := c.authed(ctx, http.MethodGet, "/api/notifications/channels", nil, &out)
	return out, err
}

// NotificationsTest sends one test message.
func (c *Client) NotificationsTest(ctx context.Context, req apitypes.NotificationTestRequest) error {
	_, err := c.authed(ctx, http.MethodPost, "/api/notifications/test", req, nil)
	return err
}
