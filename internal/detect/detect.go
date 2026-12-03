package detect

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gabriel-vasile/mimetype"
)

// Detector identifies a file's normalized MIME type from its leading header bytes.
type Detector interface {
	Detect(path string) (string, error)
}

// MagicDetector inspects only the first headerBytes of a file using pure-Go magic signatures.
type MagicDetector struct {
	headerBytes int64
	aliases     map[string]string
}

// New creates a MagicDetector bounded to headerBytes (clamped to [512, 2048] if invalid).
func New(headerBytes int, aliases map[string]string) *MagicDetector {
	if headerBytes <= 0 {
		headerBytes = 2048
	}
	normAliases := make(map[string]string, len(aliases))
	for k, v := range aliases {
		nk := NormalizeMIME(k)
		nv := NormalizeMIME(v)
		if nk != "" && nv != "" {
			normAliases[nk] = nv
		}
	}
	return &MagicDetector{
		headerBytes: int64(headerBytes),
		aliases:     normAliases,
	}
}

// Detect opens path, reads at most headerBytes bytes, and returns the normalized MIME type.
func (d *MagicDetector) Detect(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	lr := io.LimitReader(f, d.headerBytes)
	mt, err := mimetype.DetectReader(lr)
	if err != nil {
		return "", fmt.Errorf("detect mime %s: %w", path, err)
	}

	m := NormalizeMIME(mt.String())
	if alias, ok := d.aliases[m]; ok {
		return alias, nil
	}
	return m, nil
}

// NormalizeMIME strips MIME parameters (e.g. "; charset=utf-8") and lowercases the type.
func NormalizeMIME(raw string) string {
	m, _, _ := strings.Cut(raw, ";")
	return strings.ToLower(strings.TrimSpace(m))
}
