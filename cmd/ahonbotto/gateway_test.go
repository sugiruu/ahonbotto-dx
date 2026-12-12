package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestGatewayShutdown(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	closeHandler := onClose(cancel)
	closeHandler(nil, errors.New("transient"), true)
	if ctx.Err() != nil {
		t.Fatal("reconnect should remain active")
	}
	closeHandler(nil, errors.New("private"), false)
	if context.Cause(ctx) != errDisconnected {
		t.Fatal(context.Cause(ctx))
	}
}

func TestSDKLogs(t *testing.T) {
	var out bytes.Buffer
	logger := sdkLogger(&out).With("token", "secret")
	logger.Warn("rate limit exceeded", "endpoint", "/webhooks/1/secret", "retry_after", 5)
	logger.Error("error unmarshalling response body", "body", "secret", "err", errors.New("secret"))
	logger.WithGroup("http").Error("dynamic secret", "code", "secret")
	logs := out.String()
	if strings.Contains(logs, "secret") || !strings.Contains(logs, "retry_after=5") || !strings.Contains(logs, "rate limit exceeded") {
		t.Fatal(logs)
	}
}
