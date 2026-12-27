// The Apple silicon helper keeps the bounded pgzip reader. Only verification
// of an extracted file can run in parallel with its writer.
package flashplan

import (
	"io"

	"github.com/klauspost/pgzip"
)

var ImportDecoder string
var ParallelReadback bool

func localGzip(input io.Reader, _ *Artifact) (io.ReadCloser, error) {
	ImportDecoder = "pgzip"
	return pgzip.NewReaderN(input, 1<<20, 4)
}
