package syncserver

import (
	"compress/gzip"
	"io"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

type streamCompressor interface {
	io.WriteCloser
	Flush() error
}

func streamEncoding(accept string) string {
	identity, wildcard := -1.0, -1.0
	gzipQuality, zstdQuality := -1.0, -1.0
	for _, item := range strings.Split(accept, ",") {
		encoding, params, _ := strings.Cut(strings.TrimSpace(item), ";")
		quality := 1.0
		for _, param := range strings.Split(params, ";") {
			key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || !(q >= 0 && q <= 1) {
				q = 0
			}
			quality = q
			break
		}
		switch strings.ToLower(strings.TrimSpace(encoding)) {
		case "identity":
			identity = max(identity, quality)
		case "*":
			wildcard = max(wildcard, quality)
		case "gzip":
			gzipQuality = max(gzipQuality, quality)
		case "zstd":
			zstdQuality = max(zstdQuality, quality)
		}
	}
	if gzipQuality < 0 {
		gzipQuality = wildcard
	}
	if zstdQuality < 0 {
		zstdQuality = wildcard
	}
	if zstdQuality > 0 && zstdQuality >= max(identity, gzipQuality) {
		return "zstd"
	}
	if gzipQuality > 0 && gzipQuality >= identity {
		return "gzip"
	}
	return ""
}

func compressStream(w io.Writer, encoding string) (streamCompressor, error) {
	switch encoding {
	case "zstd":
		return zstd.NewWriter(w, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
	case "gzip":
		return gzip.NewWriter(w), nil
	}
	return nil, nil
}
