// Package fonts embeds an air-gapped SIL OFL 1.1 CJK + Latin TrueType font for server-side
// pure-Go watermarked PDF generation inside distroless containers.
package fonts

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"sync"
)

//go:embed cjk-regular.ttf.gz
var cjkRegularGZ []byte

var (
	cjkOnce  sync.Once
	cjkBytes []byte
	cjkErr   error
)

// CJKRegularTTF returns the decompressed TrueType bytes of the embedded SIL OFL CJK font.
func CJKRegularTTF() ([]byte, error) {
	cjkOnce.Do(func() {
		gr, err := gzip.NewReader(bytes.NewReader(cjkRegularGZ))
		if err != nil {
			cjkErr = err
			return
		}
		defer gr.Close()
		cjkBytes, cjkErr = io.ReadAll(gr)
	})
	return cjkBytes, cjkErr
}
