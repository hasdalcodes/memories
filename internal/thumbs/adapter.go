package thumbs

import (
	"context"

	"memories/internal/library"
	"memories/internal/metadata"
)

// Render implements library.Renderer.
func (s *Service) Render(ctx context.Context, it library.ThumbItem) error {
	_, err := s.Generate(ctx, Item{ID: it.ID, Path: it.Path, Kind: metadata.Kind(it.Kind), Mime: it.Mime, Duration: it.Duration})
	if err != nil && s.Log != nil {
		s.Log.Warn("thumbnail failed", "id", it.ID, "path", it.Path, "err", err)
	}
	return err
}

// Dimensions implements library.Renderer.
func (s *Service) Dimensions(path, mime string) (int, int, error) {
	r, err := Dimensions(path, mime)
	return r.Width, r.Height, err
}

// ThumbPath returns the cache path for a size name ("s" or "m").
func (s *Service) ThumbPath(id int64, size string) (string, bool) {
	sz, ok := ParseSize(size)
	if !ok {
		return "", false
	}
	return s.Path(id, sz), true
}

var _ library.Renderer = (*Service)(nil)
