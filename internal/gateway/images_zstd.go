package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

var errInvalidZstdImage = fmt.Errorf("invalid Zstandard image: %w", ErrInvalid)

func saveZstdImageUpload(ctx context.Context, path string, input io.Reader, limit int64) error {
	// Bound the archive independently of the expanded bytes counted by saveImageUpload.
	source := &imageArchiveSource{input: io.LimitedReader{
		R: imageContextReader{ctx: ctx, reader: input}, N: limit + 1,
	}}
	// Synchronous reads keep cancellation and multipart validation on the request
	// goroutine. Bound the history window independently of the disk image size.
	decoder, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(64<<20))
	if err != nil {
		return fmt.Errorf("initialize Zstandard decoder: %w", err)
	}
	defer decoder.Close()

	return saveImageUpload(ctx, path, zstdImageReader{decoder: decoder, source: source}, limit)
}

// The decoder uses io.ReadFull, which can discard an error accompanying the
// last bytes of a block. Preserve multipart, session and size errors even then.
type imageArchiveSource struct {
	input io.LimitedReader
	err   error
}

func (s *imageArchiveSource) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.input.Read(p)
	if s.input.N == 0 {
		err = ErrImageTooLarge
	}
	s.err = err

	return n, err
}

type zstdImageReader struct {
	decoder *zstd.Decoder
	source  *imageArchiveSource
}

func (r zstdImageReader) Read(p []byte) (int, error) {
	n, err := r.decoder.Read(p)
	if cause := r.source.err; cause != nil && !errors.Is(cause, io.EOF) {
		return 0, cause
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, fmt.Errorf("%w: %w", errInvalidZstdImage, err)
	}

	return n, err
}
