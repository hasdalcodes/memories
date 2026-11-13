package api

import (
	"io"
	"log/slog"
	"os"
	"testing"

	"memories/internal/thumbs"
)

func TestMain(m *testing.M) {
	thumbs.Startup(slog.New(slog.NewTextHandler(io.Discard, nil))) // quiet libvips (edit previews)
	os.Exit(m.Run())
}
