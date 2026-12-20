package main

import (
	"bytes"
	"compress/gzip"
	"net/http/httptest"
	"testing"

	"github.com/DIMO-Network/server-garage/pkg/fibercommon"
	"github.com/gofiber/fiber/v2"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

func TestMonitoringServerBoundsDecompressedBody(t *testing.T) {
	logger := zerolog.Nop()
	monApp := serveMonitoring("0", &logger)
	t.Cleanup(func() { _ = monApp.Shutdown() })

	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	_, err := zw.Write(make([]byte, fibercommon.DefaultMaxDecompressedBodyBytes+1))
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	req := httptest.NewRequest(fiber.MethodPost, "/", &body)
	req.Header.Set(fiber.HeaderContentEncoding, "gzip")
	resp, err := monApp.Test(req, -1)
	require.NoError(t, err)
	require.Equal(t, fiber.StatusRequestEntityTooLarge, resp.StatusCode)
}
